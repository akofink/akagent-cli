package derived

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/akofink/akagent-cli/internal/store"
)

func fixtureGit(t *testing.T, path string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", path}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid",
		"GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fixture git %v: %v %s", args, err, out)
	}
}

// fixtureRepo creates a repository on main with one commit and the given origin.
func fixtureRepo(t *testing.T, path, origin string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("Git unavailable")
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, path, "init", "-b", "main")
	fixtureGit(t, path, "config", "commit.gpgsign", "false")
	fixtureGit(t, path, "commit", "--allow-empty", "-m", "seed")
	fixtureGit(t, path, "remote", "add", "origin", origin)
}

func worktreeFinding(t *testing.T, registered, worktree, branch string) []Finding {
	t.Helper()
	snapshot := Snapshot{TaskID: "fixture", Task: store.Manifest{Lifecycle: "created", Condition: "active"},
		Resources:      []store.Resource{{ID: "source", Repository: "demo", Branch: branch, WorktreePath: worktree, Metadata: map[string]string{"delivery_contract": "local_only"}}},
		RepositoryPath: func(string) string { return registered }}
	return Check(snapshot, gitOnlyRunner{t: t}, Options{}).Resources[0].Findings
}

func TestRelativeOriginDoesNotMakeUnrelatedRepositoriesClones(t *testing.T) {
	root := t.TempDir()
	registered := filepath.Join(root, "a", "repo")
	other := filepath.Join(root, "b", "repo")
	fixtureRepo(t, registered, "../origin.git")
	fixtureRepo(t, other, "../origin.git")
	findings := worktreeFinding(t, registered, other, "main")
	expect(t, findings[0], StateMissing, "not_registered")
}

func TestRelativeOriginStillMatchesClonesOfOneRemote(t *testing.T) {
	root := t.TempDir()
	registered := filepath.Join(root, "repo")
	clone := filepath.Join(root, "clone")
	fixtureRepo(t, registered, "./../origin.git")
	fixtureRepo(t, clone, "../origin.git")
	expect(t, worktreeFinding(t, registered, clone, "main")[0], StateCurrent, "registered")
}

func TestDeletedWorktreeReplacedByAnotherRepositoryIsNotRegistered(t *testing.T) {
	for name, origin := range map[string]string{"other origin": "https://github.com/example/other.git", "same origin name": "../origin.git"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			registered := filepath.Join(root, "a", "repo")
			work := filepath.Join(root, "b", "work")
			fixtureRepo(t, registered, "../origin.git")
			fixtureGit(t, registered, "worktree", "add", "-b", "task", work)
			expect(t, worktreeFinding(t, registered, work, "task")[0], StateCurrent, "registered")
			if err := os.RemoveAll(work); err != nil {
				t.Fatal(err)
			}
			fixtureRepo(t, work, origin)
			fixtureGit(t, work, "checkout", "-b", "task")
			expect(t, worktreeFinding(t, registered, work, "task")[0], StateMissing, "not_registered")
		})
	}
}

func TestDeletedWorktreeReplacedByPlainDirectoryInCheckoutIsNotRegistered(t *testing.T) {
	registered := filepath.Join(t.TempDir(), "repo")
	work := filepath.Join(registered, "nested")
	fixtureRepo(t, registered, "../origin.git")
	fixtureGit(t, registered, "worktree", "add", "-b", "task", work)
	if err := os.RemoveAll(work); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	expect(t, worktreeFinding(t, registered, work, "main")[0], StateMissing, "not_registered")
}
