package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
	"github.com/akofink/akagent-cli/internal/operator/web"
	"github.com/akofink/akagent-cli/internal/store"
)

const operatorWebUsage = "Usage: akagent operator web [--no-open | --detach] [--card <ask-id>] [--idle <1m..24h>] [--format <toon|json>]"

const defaultWebIdle = 30 * time.Minute

type operatorWebDetachedView struct {
	Started bool     `json:"started"`
	Idle    string   `json:"idle"`
	Help    []string `json:"help"`
}

type operatorWebView struct {
	URL    string   `json:"url"`
	Opened bool     `json:"opened"`
	Idle   string   `json:"idle"`
	Help   []string `json:"help"`
}

// Test seams: opening a browser, and the context that stands for Ctrl-C.
var (
	openBrowser = systemOpenBrowser
	webContext  = func() (context.Context, context.CancelFunc) {
		return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	}
)

func systemOpenBrowser(url string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	cmd := exec.Command(name, url)
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return err
	case <-time.After(3 * time.Second):
		// Some openers stay until the browser exits. It started, which is enough.
		return nil
	}
}

// operatorWeb serves the inbox as a local page until Ctrl-C or the idle limit.
// The kill switch was already checked by the caller.
func operatorWeb(args []string, stdout io.Writer) int {
	// --detached is what --detach starts: the same page, with nobody reading its
	// output. It is not in the usage text.
	flags, ok := parseOperatorFlags(args, newSpec(0, []string{"--idle", "--card"}, nil, []string{"--no-open", "--detach", "--detached"}))
	detach, detached := flags.bools["--detach"], flags.bools["--detached"]
	if !ok || (flags.bools["--no-open"] && (detach || detached)) || (detach && detached) {
		return writeError(stdout, "usage", operatorWebUsage, false, "Use only --no-open or --detach, --card, --idle, and --format")
	}
	card := flags.one("--card")
	if card != "" && !validAskID(card) {
		return writeError(stdout, "usage", operatorWebUsage, false, "--card takes the id of an ask, as `akagent operator list` shows it")
	}
	idle := defaultWebIdle
	if raw := flags.one("--idle"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < time.Minute || d > 24*time.Hour {
			return writeError(stdout, "usage", operatorWebUsage, false, "--idle must be a duration from 1m through 24h, for example 30m")
		}
		idle = d
	}
	// The page answers and dismisses as the operator, so it starts only where
	// `operator answer` would run.
	if code, refused := operatorAgentGuard(stdout, "web"); refused {
		return code
	}
	root, err := store.StateRoot()
	if err != nil {
		return operatorError(stdout, err)
	}
	if _, err := openOperator(); err != nil {
		return operatorError(stdout, err)
	}
	if detach {
		return detachOperatorWeb(card, idle, flags.format, stdout)
	}
	srv, err := web.New(web.Config{Open: openOperator, Switch: operator.CheckSwitch, StateRoot: root, Idle: idle, Card: card})
	if err != nil {
		return writeError(stdout, "internal", "The page could not listen on 127.0.0.1: "+err.Error(), true, "Retry, or use `akagent operator` in the terminal")
	}
	defer func() { _ = srv.Close() }()
	ctx, stop := webContext()
	defer stop()
	view := operatorWebView{Idle: idle.String(), Help: []string{"Ctrl-C stops the page. It also stops by itself after " + idle.String() + " without use"}}
	var openErr error
	if !flags.bools["--no-open"] {
		openErr = openBrowser(srv.LaunchURL())
		view.Opened = openErr == nil
	}
	if detached && openErr != nil {
		// Nobody will see an address printed here, so there is nothing to serve.
		return writeError(stdout, "internal", "A browser could not be opened: "+operator.Neutralize(openErr.Error(), 200), true, "Run `akagent operator web --no-open` and open the address it prints")
	}
	if view.Opened {
		// The launch address is in the browser; only the plain one is printed.
		view.URL = srv.URL()
		view.Help = append(view.Help, "Opened in your browser. If no tab appeared, run `akagent operator web --no-open` and open the address it prints")
	} else {
		view.URL = srv.LaunchURL()
		view.Help = append(view.Help, "Open url in a browser on this machine. It connects one tab, once")
		if openErr != nil {
			view.Help = append(view.Help, "A browser could not be opened: "+operator.Neutralize(openErr.Error(), 200))
		}
	}
	if code := writeMessageFormat(stdout, view, flags.format); code != 0 {
		return code
	}
	idled, err := srv.Run(ctx)
	if err != nil {
		return writeError(stdout, "internal", "The page's server failed: "+err.Error(), true, "Run `akagent operator web` again")
	}
	reason := "stopped"
	if idled {
		reason = "stopped after " + idle.String() + " without use"
	}
	_, _ = fmt.Fprintln(os.Stderr, "akagent operator web: "+reason)
	return 0
}

// detachOperatorWeb starts the page in its own process and returns at once. It
// is what a click on a notification runs: the notifier waits for its command to
// end, and a page lasts until it is idle.
func detachOperatorWeb(card string, idle time.Duration, format string, stdout io.Writer) int {
	self, err := selfPath()
	if err == nil {
		argv := []string{self, "operator", "web", "--detached", "--idle", idle.String()}
		if card != "" {
			argv = append(argv, "--card", card)
		}
		err = startDetached(argv)
	}
	if err != nil {
		return writeError(stdout, "internal", "The page could not be started: "+operator.Neutralize(err.Error(), 200), true, "Run `akagent operator web` in a terminal")
	}
	return writeMessageFormat(stdout, operatorWebDetachedView{Started: true, Idle: idle.String(), Help: []string{"The page opens in your browser and runs on its own. It stops by itself after " + idle.String() + " without use"}}, format)
}
