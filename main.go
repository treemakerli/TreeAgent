// TreeAgent 是一个最小的命令行 coding agent。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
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
  treeagent models list         查看模型别名
  treeagent models set <别名> --provider <接口> --model <模型名> [--thinking enabled|disabled] [--effort low|high|max]
  treeagent models rm <别名>    删除模型别名
  treeagent models default [别名]  查看或修改默认模型
  treeagent key list            查看各接口的 key 是否已设置
  treeagent key set <接口> [key]   设置或删除 key，不传 key 时从标准输入读取
  treeagent [选项] acp          供图形客户端调用，协议见 docs/protocol.md

配置文件: ~/.treeagent/config.json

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
	model := flag.String("model", "", "模型别名，默认用配置里的 default_model")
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
	configPath := config.Path(home)

	args := flag.Args()
	serveACP := len(args) == 1 && args[0] == "acp"
	switch {
	case len(args) == 1 && args[0] == "sessions":
		return listSessions(dbPath)
	case len(args) > 0 && args[0] == "models":
		return runModels(configPath, os.Stdout, args)
	case len(args) > 0 && args[0] == "key":
		return runKeys(configPath, os.Stdin, os.Stdout, args)
	case len(args) > 0 && !serveACP:
		return usageError(fmt.Errorf("无法识别的参数 %q，任务请用 -p 传入，选项要写在子命令前面", args[0]))
	case serveACP && (*prompt != "" || *resume != "" || *dir != "." || *model != ""):
		return usageError(errors.New("acp 模式下任务、会话、工作目录和模型由客户端指定，不能用 -p、-s、-C、-model"))
	case *maxSteps < 1:
		return usageError(errors.New("-max-steps 必须大于 0"))
	}

	cwd, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return usageError(fmt.Errorf("工作目录 %s 不存在", cwd))
	}

	cfg, err := config.Load(configPath)
	if err != nil {
		return usageError(err)
	}

	// 每次请求前重新读配置，改 key 或模型后不用重启进程就生效。
	router := llm.NewRouter(func(provider string) (llm.Target, error) {
		current, err := config.Load(configPath)
		if err != nil {
			return llm.Target{}, err
		}
		baseURL, key, err := current.Target(provider)
		if err != nil {
			return llm.Target{}, err
		}
		return llm.Target{BaseURL: baseURL, APIKey: key}, nil
	})

	store, err := session.OpenStore(dbPath)
	if err != nil {
		return err
	}
	defer store.Close()

	if serveACP {
		return runACP(&acp.Server{
			Store: store, Client: router, ConfigPath: configPath, MaxSteps: *maxSteps, AutoApprove: *yes,
		})
	}

	// 新会话使用的模型快照；恢复会话沿用库里的快照，不需要解析默认模型。
	var modelSnapshot string
	var modelParams llm.ModelParams
	if *resume == "" {
		resolved, err := cfg.Resolve(*model)
		if err != nil {
			return usageError(err)
		}
		// 提前检查密钥，避免任务开始后才发现没配置。
		if _, err := cfg.Key(resolved.Provider); err != nil {
			return usageError(err)
		}
		modelSnapshot, modelParams = resolved.Snapshot(), resolved.Params()
	}

	app := &app{lines: readLines(), autoApprove: *yes}
	app.agent = &agent.Agent{
		Client:   router,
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
			Title: shorten(title, 60), Model: modelSnapshot, ModelParams: modelParams,
			CWD: cwd, SystemPrompt: agent.SystemPrompt(cwd),
		})
	}

	if *prompt != "" {
		return app.handle(*prompt)
	}
	return app.repl()
}

// runModels 处理 treeagent models 子命令，读写 config.json 里的模型别名表。
func runModels(configPath string, out io.Writer, args []string) error {
	sub := "list"
	if len(args) > 1 {
		sub = args[1]
	}
	switch sub {
	case "list":
		if len(args) > 2 {
			return usageError(errors.New("用法: treeagent models list"))
		}
		cfg, err := config.Load(configPath)
		if err != nil {
			return err
		}
		printModels(cfg, out)
		return nil
	case "set":
		fs := flag.NewFlagSet("models set", flag.ContinueOnError)
		provider := fs.String("provider", "", "内置接口：copilot 或 deepseek")
		modelName := fs.String("model", "", "接口里的模型名")
		thinking := fs.String("thinking", "", "thinking 模式：enabled 或 disabled")
		effort := fs.String("effort", "", "推理强度：low、high 或 max")
		if len(args) < 3 {
			return usageError(errors.New("用法: treeagent models set <别名> --provider <接口> --model <模型名> [--thinking enabled|disabled] [--effort low|high|max]"))
		}
		alias := args[2]
		if err := fs.Parse(args[3:]); err != nil {
			return usageError(err)
		}
		if fs.NArg() > 0 {
			return usageError(fmt.Errorf("无法识别的参数 %q", fs.Arg(0)))
		}
		if *provider == "" || *modelName == "" {
			return usageError(errors.New("models set 需要 --provider 和 --model"))
		}
		cfg, err := config.Load(configPath)
		if err != nil {
			return err
		}
		m := config.Model{Provider: *provider, Model: *modelName, Thinking: *thinking, Effort: *effort}
		if err := cfg.SetModel(alias, m); err != nil {
			return usageError(err)
		}
		fmt.Fprintf(out, "已设置模型 %s：%s/%s%s\n", alias, m.Provider, m.Model, paramsText(m.Thinking, m.Effort))
		return nil
	case "rm":
		if len(args) != 3 {
			return usageError(errors.New("用法: treeagent models rm <别名>"))
		}
		cfg, err := config.Load(configPath)
		if err != nil {
			return err
		}
		if err := cfg.DeleteModel(args[2]); err != nil {
			return usageError(err)
		}
		fmt.Fprintf(out, "已删除模型 %s\n", args[2])
		return nil
	case "default":
		if len(args) > 3 {
			return usageError(errors.New("用法: treeagent models default [别名]"))
		}
		cfg, err := config.Load(configPath)
		if err != nil {
			return err
		}
		if len(args) == 3 {
			if err := cfg.SetDefaultModel(args[2]); err != nil {
				return usageError(err)
			}
			fmt.Fprintf(out, "默认模型已设为 %s\n", args[2])
			return nil
		}
		resolved, err := cfg.Resolve("")
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "%s（%s）\n", cfg.DefaultModel, resolved.Snapshot())
		return nil
	default:
		return usageError(fmt.Errorf("models 不支持子命令 %q：可用 list、set、rm、default", sub))
	}
}

func printModels(cfg *config.Config, out io.Writer) {
	for _, alias := range cfg.ModelNames() {
		m := cfg.Models[alias]
		marker := " "
		if alias == cfg.DefaultModel {
			marker = "*"
		}
		fmt.Fprintf(out, "%s %-12s %s/%s%s\n", marker, alias, m.Provider, m.Model, paramsText(m.Thinking, m.Effort))
	}
}

func paramsText(thinking, effort string) string {
	var parts []string
	if thinking != "" {
		parts = append(parts, "thinking="+thinking)
	}
	if effort != "" {
		parts = append(parts, "effort="+effort)
	}
	if len(parts) == 0 {
		return ""
	}
	return "（" + strings.Join(parts, ", ") + "）"
}

// runKeys 处理 treeagent key 子命令。key 只写不读，输出里不出现明文。
func runKeys(configPath string, in io.Reader, out io.Writer, args []string) error {
	sub := "list"
	if len(args) > 1 {
		sub = args[1]
	}
	switch sub {
	case "list":
		if len(args) > 2 {
			return usageError(errors.New("用法: treeagent key list"))
		}
		cfg, err := config.Load(configPath)
		if err != nil {
			return err
		}
		printKeys(cfg, out)
		return nil
	case "set":
		if len(args) < 3 || len(args) > 4 {
			return usageError(errors.New("用法: treeagent key set <provider> [key]（不传 key 时从标准输入读取一行）"))
		}
		provider := args[2]
		var key string
		if len(args) == 4 {
			key = args[3]
		} else {
			line, err := bufio.NewReader(in).ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			key = line
		}
		cfg, err := config.Load(configPath)
		if err != nil {
			return err
		}
		key = strings.TrimSpace(key)
		if err := cfg.SetKey(provider, key); err != nil {
			return usageError(err)
		}
		if key == "" {
			fmt.Fprintf(out, "已删除 %s 在配置文件里的 key\n", provider)
		} else {
			fmt.Fprintf(out, "已保存 %s 的 key 到 %s\n", provider, configPath)
		}
		if p, ok := config.ProviderByID(provider); ok && cfg.KeySource(provider) == "env" {
			fmt.Fprintf(out, "注意：环境变量 %s 已设置，优先于配置文件\n", p.KeyEnv)
		}
		return nil
	default:
		return usageError(fmt.Errorf("key 不支持子命令 %q：可用 list、set", sub))
	}
}

func printKeys(cfg *config.Config, out io.Writer) {
	for _, p := range config.Providers() {
		status := "未设置（可设置环境变量 " + p.KeyEnv + "，或执行 treeagent key set " + p.ID + "）"
		switch cfg.KeySource(p.ID) {
		case "env":
			status = "已设置（来自环境变量 " + p.KeyEnv + "）"
		case "config":
			status = "已设置（来自 config.json，环境变量 " + p.KeyEnv + " 优先）"
		}
		fmt.Fprintf(out, "%-8s %s\n", p.ID, status)
	}
}

func runACP(server *acp.Server) error {
	// 客户端可能直接结束本进程，收到信号后要先停掉正在执行的命令，否则它们会变成孤儿进程。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// 客户端崩溃后写 stdout 会触发 SIGPIPE，默认行为是立即退出，同样来不及清理。
	// 不用 signal.Ignore：被忽略的信号会传给 bash 启动的子进程。
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	fmt.Fprintln(os.Stdout, "M3 QA startup")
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
