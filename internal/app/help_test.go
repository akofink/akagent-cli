package app

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// dispatchers maps each function that selects a subcommand to the command path
// it serves. TestEveryCommandHasHelp fails on a dispatcher missing from here.
var dispatchers = map[string]string{
	"Run":                          "",
	"messageCommand":               "message",
	"operatorCommand":              "operator",
	"knownOperatorSub":             "operator",
	"repositoryCommand":            "repository",
	"taskCommand":                  "task",
	"taskCheckpointCommand":        "task checkpoint",
	"taskCleanupCommand":           "task cleanup",
	"taskExecutionCommand":         "task execution",
	"taskExternalCommand":          "task external",
	"taskExternalResourceCommand":  "task external resource",
	"taskExternalExecutionCommand": "task external execution",
	"taskResourceCommand":          "task resource",
	"taskRepair":                   "task repair",
}

// Commands matched by something other than a case or a comparison on args[0].
var nestedCommands = []string{
	"worker inspect", "id generate", "task execution session add",
	"task execution session end", "task execution session resume",
	"task execution evidence list", "task execution evidence inspect",
}

var removedOrAliased = map[string]bool{
	"credential": true, "integration": true, "task record": true, "task credential": true, "task deploy": true, "task launch": true,
	"task start": true, "task attach": true, "task stop": true, "task clean": true, "task resource clean": true,
	"task execution launch": true, "task execution attach": true, "task execution stop": true,
	"task execution complete": true, "task resource add": true, "task show": true,
}

// commandFields are the expressions a dispatcher compares to a command name.
func isCommandExpr(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name == "sub"
	case *ast.IndexExpr:
		x, ok := e.X.(*ast.Ident)
		index, literal := e.Index.(*ast.BasicLit)
		return ok && x.Name == "args" && literal && index.Value == "0"
	}
	return false
}

func dispatchedCommands(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	found := append([]string(nil), nestedCommands...)
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "help") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			function, ok := decl.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			var names []string
			add := func(expr ast.Expr) {
				if literal, ok := expr.(*ast.BasicLit); ok && literal.Kind == token.STRING {
					value, _ := strconv.Unquote(literal.Value)
					if value != "" && !strings.HasPrefix(value, "-") {
						names = append(names, value)
					}
				}
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				switch n := node.(type) {
				case *ast.SwitchStmt:
					if n.Tag == nil || !isCommandExpr(n.Tag) && function.Name.Name != "knownOperatorSub" {
						return true
					}
					for _, stmt := range n.Body.List {
						for _, expr := range stmt.(*ast.CaseClause).List {
							add(expr)
						}
					}
				case *ast.BinaryExpr:
					if (n.Op == token.EQL || n.Op == token.NEQ) && isCommandExpr(n.X) {
						add(n.Y)
					}
				}
				return true
			})
			if len(names) == 0 {
				continue
			}
			prefix, known := dispatchers[function.Name.Name]
			if !known {
				t.Fatalf("%s in %s selects subcommands %q but is not listed in dispatchers", function.Name.Name, name, names)
			}
			for _, sub := range names {
				path := strings.TrimSpace(prefix + " " + sub)
				if !removedOrAliased[path] {
					found = append(found, path)
				}
			}
		}
	}
	return found
}

func stateSnapshot(t *testing.T, root string) string {
	t.Helper()
	var out strings.Builder
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		out.WriteString(path)
		if !entry.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out.Write(data)
		}
		out.WriteString("\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestEveryCommandHasHelp(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	paths := map[string]bool{"": true}
	for _, path := range dispatchedCommands(t) {
		words := strings.Fields(path)
		for i := range words {
			paths[strings.Join(words[:i+1], " ")] = true
		}
	}
	if len(paths) < 60 {
		t.Fatalf("walked only %d commands", len(paths))
	}
	for path := range paths {
		if _, ok := commandHelp[path]; path != "" && !ok {
			t.Errorf("%q has no entry in commandHelp", path)
		}
		for _, flag := range []string{"--help", "-h"} {
			args := append(strings.Fields(path), flag)
			got := runCommand(t, args)
			if got.code != 0 || !strings.HasPrefix(got.stdout, "usage:") {
				t.Errorf("%q: code %d\n%s", args, got.code, got.stdout)
			}
			if path != "" && !strings.Contains(got.stdout, "akagent "+path) {
				t.Errorf("%q usage does not name the command:\n%s", args, got.stdout)
			}
		}
	}
	for path := range commandHelp {
		if !paths[path] {
			t.Errorf("commandHelp lists %q, which no dispatcher handles", path)
		}
	}
	if snapshot := stateSnapshot(t, root); snapshot != root+"\n" {
		t.Fatalf("help changed state:\n%s", snapshot)
	}
}

func TestHelpAfterArgumentsNeverRunsTheCommand(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	for _, args := range [][]string{
		{"task", "create", "--title", "x", "--help"},
		{"task", "begin", "a", "--title", "x", "--execution-id", "e", "--command", "c", "-h"},
		{"task", "finish", "a", "succeeded", "done", "--help"},
		{"task", "archive", "a", "--help"},
		{"message", "send", "--to", "a", "--from", "b", "--text", "t", "--id", "i", "--help"},
		{"repository", "register", "n", "/tmp", "--help"},
		{"operator", "ask", "--type", "confirm", "--title", "t", "--help"},
		{"operator", "--once", "--help"},
		{"update", "--source", "/nonexistent", "--help"},
		{"id", "generate", "--help"},
		{"task", "cleanup", "add", "a", "--help", "--", "true"},
	} {
		got := runCommand(t, args)
		if got.code != 0 || !strings.HasPrefix(got.stdout, "usage:") {
			t.Errorf("%q: code %d\n%s", args, got.code, got.stdout)
		}
	}
	for _, args := range [][]string{{"nonsense", "--help"}, {"task", "nonsense", "--help"}, {"task", "resource", "clean", "-h"}} {
		if got := runCommand(t, args); got.code != 2 || !strings.Contains(got.stdout, "category: usage") {
			t.Errorf("%q: code %d\n%s", args, got.code, got.stdout)
		}
	}
	if snapshot := stateSnapshot(t, root); snapshot != root+"\n" {
		t.Fatalf("help changed state:\n%s", snapshot)
	}
}

func TestHelpFlagAfterSeparatorBelongsToTheCommand(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	if got := runCommand(t, []string{"task", "create", "--title", "x", "--task-id", "a"}); got.code != 0 {
		t.Fatal(got.stdout)
	}
	got := runCommand(t, []string{"task", "cleanup", "add", "a", "--", "true", "--help"})
	if got.code != 0 || !strings.HasPrefix(got.stdout, "task_id:") || !strings.Contains(got.stdout, "--help") {
		t.Fatal(got.stdout)
	}
}

func TestCommonUsageErrorsNameTheRightForm(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"help", "task", "archive"}, "akagent task archive --help"},
		{[]string{"help"}, "akagent --help"},
		{[]string{"--version"}, "akagent worker inspect"},
		{[]string{"task", "show", "a"}, "akagent task inspect <task-id>"},
		{[]string{"task", "events", "a", "--format", "json"}, "takes only a task ID"},
	} {
		got := runCommand(t, test.args)
		if got.code != 2 || !strings.Contains(got.stdout, test.want) {
			t.Errorf("%q: code %d, want %q\n%s", test.args, got.code, test.want, got.stdout)
		}
	}
}

func TestHelpOnRemovedCommandsKeepsTheirExplanation(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "state"))
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"credential", "--help"}, "was removed"},
		{[]string{"task", "start", "--help"}, "was removed"},
		{[]string{"task", "resource", "clean", "-h"}, "was removed"},
		{[]string{"task", "execution", "launch", "--help"}, "was removed"},
		{[]string{"worker", "deploy", "--help"}, "was removed"},
		{[]string{"task", "show", "a", "--help"}, "akagent task inspect <task-id>"},
	} {
		got := runCommand(t, test.args)
		if got.code != 2 || !strings.Contains(got.stdout, test.want) {
			t.Errorf("%q: code %d, want %q\n%s", test.args, got.code, test.want, got.stdout)
		}
	}
	if got := runCommand(t, []string{"operator", "--help"}); strings.Contains(got.stdout, "operator notify") {
		t.Errorf("internal command listed:\n%s", got.stdout)
	}
	if snapshot := stateSnapshot(t, root); snapshot != root+"\n" {
		t.Fatalf("help changed state:\n%s", snapshot)
	}
}

// A later argument compared with a word is a nested subcommand or a flag value.
// This reads comparisons and switches only, not lookups such as slices.Contains.
func TestNestedSubcommandsHaveHelp(t *testing.T) {
	known := map[string]bool{"toon": true, "json": true, "launch": true, "launch-pi": true, "deploy": true, "succeeded": true, "failed": true, "attach": true, "stop": true, "clean": true}
	for _, command := range commandTable {
		words := strings.Fields(command.path)
		if len(words) > 1 {
			known[words[len(words)-1]] = true
		}
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	later := func(expr ast.Expr) bool {
		index, ok := expr.(*ast.IndexExpr)
		if !ok {
			return false
		}
		x, named := index.X.(*ast.Ident)
		at, literal := index.Index.(*ast.BasicLit)
		return named && literal && x.Name == "args" && at.Value != "0"
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		check := func(expr ast.Expr) {
			if literal, ok := expr.(*ast.BasicLit); ok && literal.Kind == token.STRING {
				value, _ := strconv.Unquote(literal.Value)
				if value != "" && !strings.HasPrefix(value, "-") && !known[value] {
					t.Errorf("%s compares a later argument with %q, which no help entry names", name, value)
				}
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.SwitchStmt:
				if n.Tag != nil && later(n.Tag) {
					for _, stmt := range n.Body.List {
						for _, expr := range stmt.(*ast.CaseClause).List {
							check(expr)
						}
					}
				}
			case *ast.BinaryExpr:
				if (n.Op == token.EQL || n.Op == token.NEQ) && later(n.X) {
					check(n.Y)
				}
			}
			return true
		})
	}
}

func TestHelpFlagAsTextValueIsNotHelp(t *testing.T) {
	for _, flag := range []string{"--comment", "--note", "--text"} {
		var out bytes.Buffer
		if _, handled := helpCommand([]string{"operator", "answer", "ask-a-1", flag, "-h"}, &out); handled {
			t.Fatalf("%s -h was answered with help", flag)
		}
		if _, handled := helpCommand([]string{"operator", "answer", flag, "x", "--help"}, &out); !handled {
			t.Fatalf("help after %s was ignored", flag)
		}
	}
}
