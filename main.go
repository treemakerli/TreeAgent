// TreeAgent 是一个最小的命令行 coding agent。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/treemakerli/TreeAgent/internal/acp"
	"github.com/treemakerli/TreeAgent/internal/agent"
	"github.com/treemakerli/TreeAgent/internal/config"
	"github.com/treemakerli/TreeAgent/internal/llm"
	"github.com/treemakerli/TreeAgent/internal/session"
	"github.com/treemakerli/TreeAgent/internal/tools"
)

const usage = `用法:
  treeagent [选项]              交互模式
  treeagent [选项] -p "任务"    执行一个任务后退出
  treeagent sessions            列出历史会话
  treeagent [选项] acp          供图形客户端调用，协议见 docs/protocol.md

选项:
`

// exitError 指定退出码，其他错误一律为 1。脚本靠退出码区分任务没有完成的原因。
type exitError struct {
	error
	code int
}

func usageError(err error) error { return exitError{err, 2} } // 与 flag 包报错时一致

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		var exit exitError
		if errors.As(err, &exit) {
			os.Exit(exit.code)
		}
		os.Exit(1)
	}
}

func run() error {
	prompt := flag.String("p", "", "执行一个任务后退出")
	resume := flag.String("s", "", "恢复指定 ID 的会话（沿用原来的工作目录和模型）")
	dir := flag.String("C", ".", "工作目录")
	model := flag.String("model", "", "覆盖配置里的模型")
	maxSteps := flag.Int("max-steps", 20, "每个任务最多请求模型的次数")
	yes := flag.Bool("y", false, "不再逐次确认，直接执行 write、edit、bash")
	flag.Usage = func() {
		fmt.Fprint(os.Stderr, usage)
		flag.PrintDefaults()
	}
	flag.Parse()

	home, err := config.Home()
	if err != nil {
		return err
	}
	dbPath := filepath.Join(home, "treeagent.db")

	serveACP := flag.NArg() == 1 && flag.Arg(0) == "acp"
	switch {
	case flag.NArg() == 1 && flag.Arg(0) == "sessions":
		return listSessions(dbPath)
	case flag.NArg() > 0 && !serveACP:
		return usageError(fmt.Errorf("无法识别的参数 %q，任务请用 -p 传入，选项要写在子命令前面", flag.Arg(0)))
	case serveACP && (*prompt != "" || *resume != "" || *dir != "."):
		return usageError(errors.New("acp 模式下任务、会话和工作目录由客户端指定，不能用 -p、-s、-C"))
	case *maxSteps < 1:
		return usageError(errors.New("-max-steps 必须大于 0"))
	}

	cfg, err := config.Load(filepath.Join(home, "env"))
	if err != nil {
		return usageError(err)
	}
	if *model != "" {
		cfg.Model = *model
	}
	cwd, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return usageError(fmt.Errorf("工作目录 %s 不存在", cwd))
	}

	store, err := session.OpenStore(dbPath)
	if err != nil {
		return err
	}
	defer store.Close()

	client := llm.NewOpenAI(cfg.BaseURL, cfg.APIKey)
	if serveACP {
		return runACP(&acp.Server{
			Store: store, Client: client, Model: cfg.Model, MaxSteps: *maxSteps, AutoApprove: *yes,
		})
	}

	app := &app{lines: readLines(), autoApprove: *yes}
	app.agent = &agent.Agent{
		Client:   client,
		MaxSteps: *maxSteps,
		Hooks: agent.Hooks{
			OnText:       app.printText,
			OnToolCall:   app.printCall,
			OnToolResult: app.printResult,
			Approve:      app.approve,
		},
	}
	app.open = func(title string) (*session.Session, error) {
		if *resume != "" {
			return store.Load(*resume)
		}
		return store.Create(session.Meta{
			Title: shorten(title, 60), Model: cfg.Model, CWD: cwd, SystemPrompt: agent.SystemPrompt(cwd),
		})
	}

	if *prompt != "" {
		return app.handle(*prompt)
	}
	return app.repl()
}

func runACP(server *acp.Server) error {
	// 客户端可能直接结束本进程，收到信号后要先停掉正在执行的命令，否则它们会变成孤儿进程。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// 客户端崩溃后写 stdout 会触发 SIGPIPE，默认行为是立即退出，同样来不及清理。
	// 不用 signal.Ignore：被忽略的信号会传给 bash 启动的子进程。
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	return server.Serve(ctx, os.Stdin, os.Stdout)
}

type app struct {
	agent       *agent.Agent
	session     *session.Session
	open        func(title string) (*session.Session, error)
	lines       <-chan string
	autoApprove bool
	midLine     bool // stdout 当前行还没换行
}

func (a *app) repl() error {
	fmt.Fprintln(os.Stderr, "TreeAgent：输入任务开始，运行中按 Ctrl-C 中断，/quit 退出")
	for {
		fmt.Fprint(os.Stderr, "\n> ")
		line, ok := <-a.lines
		if !ok {
			fmt.Fprintln(os.Stderr)
			return nil
		}
		switch line = strings.TrimSpace(line); line {
		case "":
			continue
		case "/quit", "/exit":
			return nil
		}
		if err := a.handle(line); err != nil {
			fmt.Fprintln(os.Stderr, "错误:", err)
		}
	}
}

// handle 执行一个任务。会话在第一个任务到来时才创建，用任务内容作标题。
func (a *app) handle(prompt string) error {
	if a.session == nil {
		s, err := a.open(prompt)
		if err != nil {
			return err
		}
		a.session = s
		fmt.Fprintf(os.Stderr, "[会话 %s | %s | %s]\n", s.Meta.ID, s.Meta.Model, s.Meta.CWD)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	out, err := a.agent.Run(ctx, a.session, prompt)
	a.endLine()
	fmt.Fprintln(os.Stderr, formatSummary(out))
	if out.Timing.Wall > 0 {
		fmt.Fprintln(os.Stderr, formatTiming(out))
	}
	if err != nil {
		return err
	}
	switch out.Stop {
	case agent.MaxSteps:
		return exitError{fmt.Errorf("达到 %d 步上限，任务可能没有做完", a.agent.MaxSteps), 3}
	case agent.MaxTokens:
		return exitError{errors.New("回答达到长度上限，被截断"), 4}
	case agent.Cancelled:
		return exitError{errors.New("已中断"), 130} // 128 + SIGINT，shell 的惯例
	}
	return nil
}

// formatSummary 生成任务结束时打印在 stderr 上的统计行。
// 缓存命中率只统计输入：命中数占输入总数的百分比，四舍五入。
func formatSummary(out agent.Outcome) string {
	usage := fmt.Sprintf("%d tokens", out.Tokens)
	if out.PromptTokens > 0 || out.CompletionTokens > 0 {
		usage = fmt.Sprintf("%d tokens（输入 %d / 输出 %d", out.Tokens, out.PromptTokens, out.CompletionTokens)
		if cache := out.CacheHitTokens + out.CacheMissTokens; cache > 0 {
			usage += fmt.Sprintf("，缓存命中 %d · %d%%", out.CacheHitTokens, (out.CacheHitTokens*100+cache/2)/cache)
		}
		if out.ReasoningTokens > 0 {
			usage += fmt.Sprintf("，推理 %d", out.ReasoningTokens)
		}
		if out.Credit > 0 {
			usage += "，credit " + strconv.FormatFloat(out.Credit, 'f', -1, 64)
		}
		usage += "）"
	}
	return fmt.Sprintf("[%d 步 | %d 次工具调用 | %s]", out.Steps, out.ToolCalls, usage)
}

// formatTiming 生成任务结束时打印在 stderr 上的耗时分布行。
func formatTiming(out agent.Outcome) string {
	return fmt.Sprintf("[耗时 %s | 上下文 %s | 模型 %s | 工具 %s | 确认 %s | 其他 %s | 首包均值 %s | 吞吐 %.1f tok/s]",
		formatSeconds(out.Timing.Wall), formatSeconds(out.Timing.ContextBuild), formatSeconds(out.Timing.LLM),
		formatSeconds(out.Timing.Tool), formatSeconds(out.Timing.Approval), formatSeconds(out.Overhead()),
		formatSeconds(out.AvgTTFT()), out.Throughput())
}

// formatSeconds 对 100ms 以内的耗时用毫秒显示，避免小耗时被四舍五入成 0.00s。
func formatSeconds(d time.Duration) string {
	if d < 100*time.Millisecond {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	return fmt.Sprintf("%.2fs", d.Seconds())
}

func (a *app) printText(s string) {
	fmt.Print(s)
	a.midLine = !strings.HasSuffix(s, "\n")
}

func (a *app) endLine() {
	if a.midLine {
		fmt.Println()
		a.midLine = false
	}
}

func (a *app) printCall(call llm.ToolCall) {
	name, args := call.Function.Name, call.Function.Arguments
	a.endLine()
	// 需要确认时完整内容由 approve 展示，这里不重复。
	if a.autoApprove || !tools.NeedsApproval(name) {
		fmt.Fprintf(os.Stderr, "[%s] %s\n", name, shorten(args, 160))
	}
}

func (a *app) printResult(call llm.ToolCall, r tools.Result, elapsed time.Duration) {
	name := call.Function.Name
	status := "完成"
	if r.IsError {
		status = "失败: " + shorten(r.Output, 160)
	} else if name == "bash" {
		status, _, _ = strings.Cut(r.Output, "\n")
	}
	fmt.Fprintf(os.Stderr, "[%s] %s (%s)\n", name, status, elapsed.Round(time.Millisecond))
}

func (a *app) approve(ctx context.Context, call llm.ToolCall) bool {
	if a.autoApprove {
		return true
	}
	name, args := call.Function.Name, call.Function.Arguments
	fmt.Fprintf(os.Stderr, "\n--- %s ---\n%s\n执行吗？[y/N] ", name, describe(name, args))
	select {
	case <-ctx.Done():
		fmt.Fprintln(os.Stderr)
		return false
	case line, ok := <-a.lines:
		if !ok {
			fmt.Fprintln(os.Stderr, "\n没有可用的输入，按拒绝处理。非交互运行请加 -y")
			return false
		}
		answer := strings.ToLower(strings.TrimSpace(line))
		return answer == "y" || answer == "yes"
	}
}

// describe 展示将要发生的完整改动，不省略，确认的人需要看到全部内容。
func describe(name, raw string) string {
	prefix := func(mark, text string) string {
		return mark + strings.ReplaceAll(text, "\n", "\n"+mark)
	}
	deref := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	text := raw
	switch name {
	case "bash":
		var a tools.BashArgs
		if json.Unmarshal([]byte(raw), &a) == nil {
			text = a.Command
		}
	case "write":
		var a tools.WriteArgs
		if json.Unmarshal([]byte(raw), &a) == nil {
			text = a.Path + "\n" + prefix("+ ", deref(a.Content))
		}
	case "edit":
		var a tools.EditArgs
		if json.Unmarshal([]byte(raw), &a) == nil {
			text = a.Path + "\n" + prefix("- ", a.OldString) + "\n" + prefix("+ ", deref(a.NewString))
			if a.ReplaceAll {
				text += "\n（替换所有匹配）"
			}
		}
	}
	return visible(text)
}

// visible 把控制字符显示成可见形式，防止终端转义序列盖住真实命令。
func visible(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r != '\n' && r != '\t' && !unicode.IsPrint(r) {
			fmt.Fprintf(&b, "\\u%04x", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// readLines 由唯一的 goroutine 读标准输入，任务输入和确认共用，等待确认时也能响应 Ctrl-C。
func readLines() <-chan string {
	lines := make(chan string)
	go func() {
		defer close(lines)
		reader := bufio.NewReader(os.Stdin)
		for {
			line, err := reader.ReadString('\n')
			if line != "" {
				lines <- line
			}
			if err != nil {
				return
			}
		}
	}()
	return lines
}

func listSessions(dbPath string) error {
	store, err := session.OpenStore(dbPath)
	if err != nil {
		return err
	}
	defer store.Close()
	metas, err := store.List()
	if err != nil {
		return err
	}
	if len(metas) == 0 {
		fmt.Println("还没有会话")
	}
	for _, m := range metas {
		fmt.Printf("%s  %s  %s  %s\n", m.ID, m.CreatedAt.Local().Format("2006-01-02 15:04"), m.CWD, shorten(m.Title, 60))
	}
	return nil
}

func shorten(s string, limit int) string {
	runes := []rune(visible(strings.Join(strings.Fields(s), " ")))
	if len(runes) <= limit {
		return string(runes)
	}
	return string(runes[:limit]) + "..."
}
