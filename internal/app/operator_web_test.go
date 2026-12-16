package app

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runOperatorWeb runs `operator web` against a temporary store. The context
// that stands for Ctrl-C is already canceled, so a run that starts stops at
// once, and no real browser is opened.
func runOperatorWeb(t *testing.T, opener func(string) error, args ...string) (code int, out string, opened []string) {
	t.Helper()
	oldOpen, oldContext := openBrowser, webContext
	t.Cleanup(func() { openBrowser, webContext = oldOpen, oldContext })
	openBrowser = func(u string) error {
		opened = append(opened, u)
		return opener(u)
	}
	webContext = func() (context.Context, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx, cancel
	}
	var buf bytes.Buffer
	code = Run(append([]string{"operator", "web"}, args...), &buf)
	return code, buf.String(), opened
}

func webTestEnv(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_STATE_HOME", root)
	t.Setenv("AKAGENT_OPERATOR", "")
	t.Setenv("AKAGENT_TASK_ID", "")
	t.Setenv("AKAGENT_EXECUTION_ID", "")
	t.Setenv("AGENT_INBOX_MODE", "")
	return root
}

func openerOK(string) error { return nil }

func TestOperatorWebRefusedInDispatchedAgentEnvironments(t *testing.T) {
	for name, value := range map[string]string{"AKAGENT_TASK_ID": "t1", "AKAGENT_EXECUTION_ID": "e1", "AGENT_INBOX_MODE": "unattended"} {
		t.Run(name, func(t *testing.T) {
			webTestEnv(t)
			t.Setenv(name, value)
			for _, args := range [][]string{nil, {"--no-open"}} {
				code, out, opened := runOperatorWeb(t, openerOK, args...)
				if code != 1 || !strings.Contains(out, "refused") || !strings.Contains(out, name) || strings.Contains(out, "127.0.0.1") || len(opened) != 0 {
					t.Fatalf("code %d opened %v\n%s", code, opened, out)
				}
			}
		})
	}
}

func TestOperatorWebRefusedByTheKillSwitch(t *testing.T) {
	t.Run("environment", func(t *testing.T) {
		webTestEnv(t)
		t.Setenv("AKAGENT_OPERATOR", "off")
		code, out, opened := runOperatorWeb(t, openerOK)
		if code != 1 || !strings.Contains(out, "disabled") || len(opened) != 0 {
			t.Fatalf("code %d opened %v\n%s", code, opened, out)
		}
	})
	t.Run("marker file", func(t *testing.T) {
		root := webTestEnv(t)
		if err := os.MkdirAll(filepath.Join(root, "akagent"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "akagent", "operator.disabled"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		code, out, opened := runOperatorWeb(t, openerOK, "--no-open")
		if code != 1 || !strings.Contains(out, "disabled") || strings.Contains(out, "127.0.0.1") || len(opened) != 0 {
			t.Fatalf("code %d opened %v\n%s", code, opened, out)
		}
	})
}

func TestOperatorWebNoOpenPrintsTheLaunchAddress(t *testing.T) {
	webTestEnv(t)
	code, out, opened := runOperatorWeb(t, openerOK, "--no-open")
	if code != 0 || len(opened) != 0 || !strings.Contains(out, "http://127.0.0.1:") || !strings.Contains(out, "/#t=") || !strings.Contains(out, "opened: false") {
		t.Fatalf("code %d opened %v\n%s", code, opened, out)
	}
}

func TestOperatorWebKeepsTheTicketOutOfItsOutputWhenItOpensTheBrowser(t *testing.T) {
	webTestEnv(t)
	code, out, opened := runOperatorWeb(t, openerOK)
	if code != 0 || len(opened) != 1 {
		t.Fatalf("code %d opened %v\n%s", code, opened, out)
	}
	launch, err := url.Parse(opened[0])
	if err != nil || !strings.HasPrefix(launch.Fragment, "t=") {
		t.Fatalf("the browser got %q", opened[0])
	}
	if host, _, err := net.SplitHostPort(launch.Host); err != nil || host != "127.0.0.1" {
		t.Fatalf("the browser got host %q", launch.Host)
	}
	if strings.Contains(out, "#t=") || strings.Contains(out, strings.TrimPrefix(launch.Fragment, "t=")) || !strings.Contains(out, "opened: true") || !strings.Contains(out, launch.Host) {
		t.Fatalf("output:\n%s", out)
	}
}

func TestOperatorWebPrintsTheLaunchAddressWhenNoBrowserOpens(t *testing.T) {
	webTestEnv(t)
	code, out, opened := runOperatorWeb(t, func(string) error { return errors.New("no opener here") })
	if code != 0 || len(opened) != 1 || !strings.Contains(out, "/#t=") || !strings.Contains(out, "no opener here") {
		t.Fatalf("code %d opened %v\n%s", code, opened, out)
	}
}

func TestOperatorWebUsage(t *testing.T) {
	webTestEnv(t)
	for _, args := range [][]string{{"--idle", "soon"}, {"--idle", "10s"}, {"--idle", "48h"}, {"--port", "8080"}, {"extra"}} {
		code, out, opened := runOperatorWeb(t, openerOK, args...)
		if code != 2 || !strings.Contains(out, "usage") || len(opened) != 0 {
			t.Fatalf("%v: code %d opened %v\n%s", args, code, opened, out)
		}
	}
	code, out, _ := runOperatorWeb(t, openerOK, "--help")
	if code != 0 || !strings.Contains(out, "--no-open") {
		t.Fatalf("help: code %d\n%s", code, out)
	}
}
