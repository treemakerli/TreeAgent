package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/treemakerli/TreeAgent/internal/config"
)

const (
	defaultBashTimeout = 30 * time.Second
	maxBashTimeout     = 120 * time.Second
	maxBashOutput      = 16_000 // stdout、stderr 各自的字节上限
)

func bash(ctx context.Context, cwd string, a BashArgs) Result {
	if strings.TrimSpace(a.Command) == "" {
		return fail("command is required")
	}
	timeout := defaultBashTimeout
	if a.TimeoutMS > 0 {
		timeout = min(time.Duration(a.TimeoutMS)*time.Millisecond, maxBashTimeout)
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var stdout, stderr headTail
	cmd := exec.CommandContext(runCtx, "bash", "-c", a.Command)
	cmd.Dir = cwd
	cmd.Env = envWithoutKey()
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// 独立进程组：超时或中断时连同子进程一起结束，而不只是 bash 自己。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	// 后台进程可能一直占着管道，bash 退出后最多再等这么久。
	cmd.WaitDelay = time.Second

	err := cmd.Run()

	var status string
	var exitErr *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return fail("command interrupted by user\n%s", sections(&stdout, &stderr))
	case runCtx.Err() != nil:
		return fail("command timed out after %s\n%s", timeout, sections(&stdout, &stderr))
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		status = "exit_code: 0"
	case errors.As(err, &exitErr):
		// 非零退出码是正常信息（比如测试失败），交给模型判断。
		status = fmt.Sprintf("exit_code: %d", exitErr.ExitCode())
	default:
		return fail("failed to run bash: %v", err)
	}
	return ok("%s\n%s", status, sections(&stdout, &stderr))
}

func sections(stdout, stderr *headTail) string {
	var parts []string
	if s := stdout.String(); s != "" {
		parts = append(parts, "stdout:\n"+s)
	}
	if s := stderr.String(); s != "" {
		parts = append(parts, "stderr:\n"+s)
	}
	if len(parts) == 0 {
		return "(no output)"
	}
	return strings.Join(parts, "\n")
}

// envWithoutKey 避免模型执行 env 之类的命令时把密钥带进会话。
func envWithoutKey() []string {
	var env []string
	for _, kv := range os.Environ() {
		secret := false
		for _, name := range config.KeyEnvNames() {
			if strings.HasPrefix(kv, name+"=") {
				secret = true
				break
			}
		}
		if !secret {
			env = append(env, kv)
		}
	}
	return env
}

// headTail 只保留输出的开头和结尾，内存占用有上限。
type headTail struct {
	head, tail []byte
	total      int
}

func (h *headTail) Write(p []byte) (int, error) {
	const half = maxBashOutput / 2
	n := len(p)
	h.total += n
	if room := half - len(h.head); room > 0 {
		take := min(room, len(p))
		h.head = append(h.head, p[:take]...)
		p = p[take:]
	}
	h.tail = append(h.tail, p...)
	if len(h.tail) > 2*half {
		h.tail = append([]byte(nil), h.tail[len(h.tail)-half:]...)
	}
	return n, nil
}

func (h *headTail) String() string {
	const half = maxBashOutput / 2
	tail := h.tail[max(0, len(h.tail)-half):]
	s := string(h.head)
	if omitted := h.total - len(h.head) - len(tail); omitted > 0 {
		s += fmt.Sprintf("\n... [%d bytes omitted] ...\n", omitted)
	}
	return strings.TrimRight(strings.ToValidUTF8(s+string(tail), "?"), "\n")
}
