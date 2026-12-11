package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDecodeCoordinatorRoute(t *testing.T) {
	address := "workflow:v1:" + strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, json, status, addr string
	}{
		{"available", `{"reason":"valid","route":{"address":"` + address + `"}}`, "available", address},
		{"missing", `{"reason":"no_alias","route":null}`, "not configured", ""},
		{"stale", `{"reason":"alias_destination_unavailable","route":{"address":"` + address + `"}}`, "stale (destination unavailable)", ""},
		{"malformed", `{"reason":"valid","route":{"address":"arbitrary:destination"}}`, "route unavailable", ""},
		{"invalid json", "{", "route unavailable", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := decodeCoordinatorRoute([]byte(tc.json)); got.Status != tc.status || got.Address != tc.addr {
				t.Fatalf("route = %+v", got)
			}
		})
	}
}

func TestReadCoordinatorRouteUsesReadOnlyResolver(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if got := ReadCoordinatorRoute(); got.Status != "resolver not installed" || got.Address != "" {
		t.Fatalf("missing resolver = %+v", got)
	}
	const resolver = `#!/bin/sh
[ "$#" = 4 ] && [ "$1" = --format ] && [ "$2" = json ] && [ "$3" = machine-coordinator ] && [ "$4" = read ] || exit 1
printf '%s\n' '{"reason":"no_alias","route":null}'
`
	if err := os.WriteFile(filepath.Join(dir, "agent-workflow"), []byte(resolver), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := ReadCoordinatorRoute(); got.Status != "not configured" || got.Address != "" {
		t.Fatalf("unconfigured resolver = %+v", got)
	}
}

func TestCoordinatorRouteOnlyLooksUpWhenOpeningHelp(t *testing.T) {
	s := newFixture(t).session()
	address := "workflow:v1:" + strings.Repeat("b", 64)
	calls := 0
	s.Coordinator = func() CoordinatorRoute {
		calls++
		if calls == 1 {
			return CoordinatorRoute{Status: "available", Address: address}
		}
		return CoordinatorRoute{Status: "stale (destination unavailable)"}
	}
	s.Refresh()
	s.keys("r")
	_ = render(s, 80, 24)
	if calls != 0 {
		t.Fatalf("lookup called %d times outside help", calls)
	}
	s.keys("?")
	s.Refresh()
	if screen := render(s, 80, 24); calls != 1 || !strings.Contains(screen, address) || !strings.Contains(screen, "Machine coordinator: available") {
		t.Fatalf("help after %d lookups:\n%s", calls, screen)
	}
	s.keys("<Esc>?")
	if screen := render(s, 80, 24); calls != 2 || strings.Contains(screen, address) || !strings.Contains(screen, "Machine coordinator: stale") {
		t.Fatalf("help after %d lookups:\n%s", calls, screen)
	}
}
