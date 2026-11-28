package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// real runs actions on the Mac.
type real struct{ timeout time.Duration }

func (r real) Run(a Action) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
	defer cancel()
	switch {
	case a.Shell != "":
		// a login shell: a LaunchAgent's PATH is minimal
		return command(ctx, "/bin/zsh", "-lc", a.Shell)
	case a.Open != "":
		if strings.Contains(a.Open, "/") {
			return command(ctx, "/usr/bin/open", "--", expand(a.Open))
		}
		return command(ctx, "/usr/bin/open", "-a", a.Open)
	case a.Keys != "":
		mods, key, err := parseKeys(a.Keys)
		if err != nil {
			return "", err
		}
		return "", sendKeys(mods, key)
	case a.Media != "":
		return "", sendMedia(a.Media)
	case a.Webhook != nil:
		return post(ctx, a.Webhook)
	}
	return "", errors.New("no action")
}

func expand(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, rest)
		}
	}
	return p
}

func command(ctx context.Context, name string, args ...string) (string, error) {
	c := exec.CommandContext(ctx, name, args...)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	c.Cancel = func() error { return syscall.Kill(-c.Process.Pid, syscall.SIGKILL) }
	c.WaitDelay = time.Second
	out, err := c.CombinedOutput()
	if ctx.Err() != nil {
		return string(out), errors.New("timed out")
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return string(out), fmt.Errorf("exit status %d", exit.ExitCode())
	}
	return string(out), err
}

func post(ctx context.Context, w *Webhook) (string, error) {
	req, err := http.NewRequestWithContext(ctx, w.method(), w.URL, strings.NewReader(w.Body))
	if err != nil {
		return "", err
	}
	if w.Body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", errors.New("request failed")
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	if res.StatusCode >= 300 {
		return string(b), fmt.Errorf("HTTP %d", res.StatusCode)
	}
	return string(b), nil
}

// simulated acts on nothing: it takes a moment and says what it would have done.
type simulated struct{}

func (simulated) Run(a Action) (string, error) {
	time.Sleep(900 * time.Millisecond)
	if strings.Contains(a.Shell, "false") {
		return "simulated failure", errors.New("exit status 1")
	}
	return "simulated\n" + a.String(), nil
}
