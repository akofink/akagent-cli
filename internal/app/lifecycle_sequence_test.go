package app

// A stateful test of the task and execution lifecycle. It runs random command
// sequences against a temporary store and checks four rules after every step.
//
// A seeded walk runs with the normal tests. To search further:
//
//	go test ./internal/app -run '^$' -fuzz '^FuzzLifecycleSequences$' -fuzztime 5m -fuzzminimizetime 1x
//
// Add -parallel to use fewer than all CPUs.
//
// A failure prints the shortest failing command sequence that it can find.

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/akofink/akagent-cli/internal/store"
)

const (
	// A refusal is any non-zero exit.
	ruleRefused = "a refused command leaves the store unchanged"
	// Only an execution that `task begin` creates is admitted. Repeating an
	// existing execution ID is idempotent, and `task execution create` is
	// unguarded (docs/derived-state.md).
	ruleOneOpen = "an attempt created by task begin is the only open one, apart from handed off or taken over ones"
	// Terminal means finished, completed or archived.
	ruleTerminal = "a terminal task accepts no new execution"
	// A replay of an acknowledged operation, or a declaration of the completion
	// or archive already recorded, may succeed but leaves the written record as
	// it was, apart from its receipts.
	ruleStale = "a write with a stale expected revision is refused"
)

const (
	managedTask  = "m"
	externalTask = "x"
	stepsPerWalk = 80
	// bytesPerStep is more than the choices of any one command consume.
	bytesPerStep = 28
	seededWalks  = 40
	// diskWalks is the smaller set for hosts with no memory filesystem.
	diskWalks = 6
	// The store flushes every write, which makes long walks slow on a disk.
	memoryFilesystem = "/dev/shm"
)

// storeDir returns an empty directory for one store, in memory when possible.
func storeDir(t *testing.T) (dir string, inMemory bool) {
	t.Helper()
	dir, err := os.MkdirTemp(memoryFilesystem, "akagent-sequence-test-")
	if err != nil {
		return t.TempDir(), false
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir, true
}

// choices turns a byte string into the decisions of one walk, so that the
// seeded walk and the fuzzer share one generator.
type choices struct{ data []byte }

func seededChoices(seed uint64) []byte {
	source := rand.NewPCG(seed, 0)
	data := make([]byte, 0, stepsPerWalk*bytesPerStep)
	for len(data) < cap(data) {
		data = append(data, byte(source.Uint64()>>32))
	}
	return data
}

func (c *choices) n(limit int) int {
	if len(c.data) < 2 {
		c.data = nil
		return 0
	}
	value := int(binary.BigEndian.Uint16(c.data)) % limit
	c.data = c.data[2:]
	return value
}

func (c *choices) of(values ...string) string { return values[c.n(len(values))] }

type taskRecords struct {
	exists     bool
	manifest   store.Manifest
	executions map[string]store.Execution
	resources  map[string]store.Resource
	checkpoint store.Checkpoint
}

type storeRecords struct {
	tasks map[string]taskRecords
	files map[string]string
}

type violation struct{ rule, detail string }

type world struct {
	t       *testing.T
	state   *store.Store
	current storeRecords
	// acknowledged holds "<record>|<operation ID>" for successful writes.
	acknowledged map[string]bool
	stats        map[string]int
}

func newWorld(t *testing.T, stats map[string]int) *world {
	t.Helper()
	root, _ := storeDir(t)
	t.Setenv("XDG_STATE_HOME", root)
	// Keep the caller's own terminal and execution out of the records.
	for _, name := range []string{"HC_TERMINAL_ID", "TMUX_PANE", "AKAGENT_TASK_ID", "AKAGENT_EXECUTION_ID", "CLAUDE_PID", "CLAUDE_CODE_SESSION_ID"} {
		t.Setenv(name, "")
	}
	state, err := store.Open()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(state.Root(), root+string(filepath.Separator)) {
		t.Fatalf("store %q is outside the test directory", state.Root())
	}
	w := &world{t: t, state: state, acknowledged: map[string]bool{}, stats: stats}
	w.current = w.read()
	return w
}

func (w *world) read() storeRecords {
	w.t.Helper()
	must := func(err error) {
		if err != nil {
			w.t.Fatal(err)
		}
	}
	records := storeRecords{tasks: map[string]taskRecords{}, files: map[string]string{}}
	must(filepath.WalkDir(w.state.Root(), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			// Lock files are coordination, not stored state.
			if entry.Name() == "locks" {
				return filepath.SkipDir
			}
			records.files[path] = "directory"
			return nil
		}
		// Events pile up, and the store only ever writes a new file, so the
		// file's identity stands for its content without reading it.
		if filepath.Base(filepath.Dir(path)) == "events" {
			info, err := entry.Info()
			if err != nil {
				return err
			}
			stat, ok := info.Sys().(*syscall.Stat_t)
			if !ok {
				return fmt.Errorf("no inode for %s", path)
			}
			records.files[path] = fmt.Sprintf("inode %d, %d bytes", stat.Ino, info.Size())
			return nil
		}
		data, err := os.ReadFile(path)
		if err == nil && entry.Name() == "manifest.json" {
			data, err = withoutWriteTime(data)
		}
		records.files[path] = string(data)
		return err
	}))
	// Most commands are refused, and unchanged files hold unchanged records.
	if equalFiles(w.current.files, records.files) {
		records.tasks = w.current.tasks
		return records
	}
	for _, id := range []string{managedTask, externalTask} {
		envelope, err := w.state.ReadManifest(id)
		if store.IsKind(err, store.KindNotFound) {
			continue
		}
		must(err)
		task := taskRecords{exists: true, executions: map[string]store.Execution{}, resources: map[string]store.Resource{}}
		task.manifest, err = envelope.DecodeManifest()
		must(err)
		ids, err := w.state.ExecutionIDs(id)
		must(err)
		for _, executionID := range ids {
			task.executions[executionID], err = w.state.ReadExecution(id, executionID)
			must(err)
		}
		for _, resourceID := range strings.Split(task.manifest.ResourceIDs, ",") {
			if resourceID != "" {
				task.resources[resourceID], err = w.state.ReadResource(id, resourceID)
				must(err)
			}
		}
		task.checkpoint, err = w.state.ReadCheckpoint(id)
		if !store.IsKind(err, store.KindNotFound) {
			must(err)
		}
		records.tasks[id] = task
	}
	return records
}

// withoutWriteTime drops the envelope's own write time. Rewriting a manifest
// with the same content, as a refused repeat of `task begin` does, is not a
// change to the stored state: nothing reads that time.
func withoutWriteTime(data []byte) ([]byte, error) {
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(data, &envelope); err != nil {
		return nil, err
	}
	delete(envelope, "observed_at")
	return json.Marshal(envelope)
}

// next picks a command. It reads the stored records so that revisions are
// usually current and sometimes stale.
func (w *world) next(c *choices, step int) []string {
	pick := c.n(100)
	task, other := managedTask, externalTask
	if pick >= 62 {
		task, other = other, task
	}
	// Some commands go to the wrong provenance, to be refused.
	if c.n(12) == 0 {
		task = other
	}
	records := w.current.tasks[task]
	execution := c.of("e1", "e2", "e3")
	second := c.of("e1", "e2", "e3")
	resource := c.of("r1", "r2")
	// likely replaces a random ID with one the command can act on, most times.
	likely := func(random string, fits func(store.Execution) bool) string {
		var ids []string
		for id, record := range records.executions {
			if fits(record) {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 || c.n(4) == 0 {
			return random
		}
		slices.Sort(ids)
		return ids[c.n(len(ids))]
	}
	if len(records.resources) > 0 && c.n(4) != 0 {
		ids := slices.Sorted(maps.Keys(records.resources))
		resource = ids[c.n(len(ids))]
	}
	open := func(e store.Execution) bool { return e.Lifecycle != "finished" }
	closed := func(e store.Execution) bool { return e.Lifecycle == "finished" }
	handedOff := func(e store.Execution) bool { return open(e) && e.Activity == "handed off" }
	operation := fmt.Sprintf("n%d", step)
	if c.n(3) == 0 {
		operation = c.of("o1", "o2", "o3")
	}
	caller := "a"
	if c.n(12) == 0 {
		caller = "b"
	}
	revision := func(current uint64) string {
		if c.n(4) == 0 {
			current = []uint64{current + 1, current - min(current, 1), 0, 1}[c.n(4)]
		}
		return strconv.FormatUint(current, 10)
	}
	external := func() []string { return []string{"--caller-id", caller, "--operation-id", operation} }
	guarded := func(current uint64) []string { return append(external(), "--expected-revision", revision(current)) }
	completion := func(current uint64) []string {
		return append(guarded(current), "--contract", "c", "--result", c.of("succeeded", "succeeded", "failed"))
	}
	command := func(words ...string) []string { return append([]string{"task"}, words...) }

	switch {
	// Managed commands.
	case pick < 17:
		if c.n(25) == 0 {
			execution = "bad id"
		}
		args := command("begin", task, "--title", c.of("T", "T", "T", "T", "U"), "--execution-id", execution, "--command", "c")
		if c.n(3) == 0 {
			args = append(args, "--takeover-from", likely(c.of("e1", "e2", "e3", "nope"), open))
		}
		return args
	case pick < 19:
		args := command("create", "--task-id", task, "--title", "T")
		if c.n(3) == 0 {
			args = append(args, "--repository", "repo")
		}
		return args
	case pick < 24:
		return command("execution", "create", task, "--execution-id", execution, "--target", "external", "--command", "c")
	case pick < 33:
		execution = likely(execution, open)
		args := command("execution", "publish", task, execution, "--condition")
		if c.n(2) == 0 {
			return append(args, "waiting", "--activity", "handed off")
		}
		return append(args, c.of("active", "active", "waiting", "blocked", "none"))
	case pick < 34:
		return command("publish", task, "--condition", c.of("active", "waiting", "failed", "none"))
	case pick < 41:
		execution = likely(execution, handedOff)
		second = likely(second, func(e store.Execution) bool { return open(e) && e.Condition == "active" && !handedOff(e) })
		return command("execution", "handoff", task, execution, "--successor-execution", second, "--operation-id", operation,
			"--expected-revision", revision(records.executions[execution].Revision), "--takeover-verified", "--predecessor-closed")
	case pick < 44:
		execution = likely(execution, open)
		return append(command("execution", "finish", task, execution), completion(records.executions[execution].Revision)...)
	case pick < 45:
		return command("deliver", task, execution, "--contract", "c", "--result", "succeeded", "--summary", "done", "--verified")
	case pick < 46:
		return command("finish", task, c.of("succeeded", "failed"), c.of("done", "other"))
	case pick < 51:
		return command("archive", task)
	case pick < 52:
		execution = likely(execution, closed)
		return command("execution", "archive", task, execution)
	case pick < 54:
		return command("disposition", task, c.of("in-flight", "deferred", "terminal"), "--reason", c.of("one", "two"),
			"--expected-revision", revision(records.manifest.DispositionRevision))
	case pick < 56:
		return command("checkpoint", "write", task, "--idempotency-key", operation, "--expected-revision", revision(records.checkpoint.Revision),
			"--task-kind", "change", "--completion-contract", "c", "--next-action", c.of("one", "two"))
	case pick < 58:
		return command("resource", "create", task, "--repository", "repo", "--resource-id", resource)
	case pick < 60:
		return command("resource", "archive", task, resource)
	case pick < 61:
		return command("update", task, "--metadata", "k="+c.of("one", "two"))
	case pick < 62:
		return command("repair", "terminal-executions", "--task-id", task, "--execution-id", execution, "--apply",
			"--expected-revision", revision(records.executions[execution].Revision), "--contract", "c", "--verified-ended")

	// External commands.
	case pick < 66:
		return append(command("external", "create", task, "--title", "T"), external()...)
	case pick < 72:
		args := append(command("external", "resource", "create", task, "--resource-id", resource, "--repository", "repo", "--branch", "b",
			"--base", "1", "--head", c.of("1", "2"), "--worktree", "/nowhere"), external()...)
		if current := records.resources[resource].Revision; current != 0 && c.n(2) == 0 {
			args = append(args, "--expected-revision", revision(current))
		}
		return args
	case pick < 80:
		return append(command("external", "execution", "create", task, "--execution-id", execution, "--resource", resource), external()...)
	case pick < 84:
		return append(append(command("execution", "observe", task, execution), guarded(records.executions[execution].Revision)...),
			"--source", "s", "--observed-at", "2026-01-02T03:04:05Z", "--host-id", "h", "--boot-id", "b", "--result", c.of("one", "two"))
	case pick < 89:
		execution = likely(execution, open)
		return append(command("execution", "finish", task, execution), completion(records.executions[execution].Revision)...)
	case pick < 90:
		return append(command("external", "finish", task), completion(records.manifest.Revision)...)
	case pick < 95:
		return append(command("external", "archive", task), guarded(records.manifest.Revision)...)
	case pick < 98:
		execution = likely(execution, closed)
		return append(command("external", "execution", "archive", task, execution), guarded(records.executions[execution].Revision)...)
	default:
		return append(command("external", "resource", "archive", task, resource), guarded(records.resources[resource].Revision)...)
	}
}

// step runs one command and checks every rule against the records before and
// after it.
func (w *world) step(args []string) *violation {
	w.t.Helper()
	before := w.current
	result := runCommand(w.t, args)
	after := w.read()
	w.current = after
	ok := result.code == 0
	verb := commandVerb(args)
	if ok {
		w.stats["ok "+verb]++
	} else {
		w.stats["refused"]++
	}

	if !ok && !equalFiles(before.files, after.files) {
		if !w.knownBeginResidue(args, before, after) {
			return &violation{ruleRefused, result.stdout + differences(before.files, after.files)}
		}
		w.stats[gapBeginResidue]++
	}
	for id, task := range after.tasks {
		previous := before.tasks[id]
		if !terminal(previous.manifest) {
			continue
		}
		if (verb == "begin" || verb == "external execution create") && slices.Contains(args, id) {
			if _, had := previous.executions[flagValue(args, "--execution-id")]; !had {
				w.stats["new execution attempted on a terminal task"]++
			}
		}
		for executionID := range task.executions {
			if _, had := previous.executions[executionID]; had {
				continue
			}
			// Known gap: `task execution create` does not refuse a terminal
			// managed task. Remove this exception when it does.
			if verb != "execution create" {
				return &violation{ruleTerminal, fmt.Sprintf("task %s gained execution %s", id, executionID)}
			}
			w.stats[gapTerminalCreate]++
		}
	}
	if verb == "begin" && ok {
		if found := w.checkAdmission(args, before.tasks[args[2]]); found != nil {
			return found
		}
	}
	return w.checkRevision(args, ok, before, after)
}

func (w *world) checkAdmission(args []string, previous taskRecords) *violation {
	id, takeover := flagValue(args, "--execution-id"), flagValue(args, "--takeover-from")
	handedOff := func(e store.Execution) bool { return e.Condition == "waiting" && e.Activity == "handed off" }
	if repeated, found := previous.executions[id]; found {
		if !isOpen(repeated) {
			return &violation{ruleOneOpen, "began the closed execution " + id + " again"}
		}
		for otherID, other := range previous.executions {
			if otherID != id && handedOff(repeated) && isOpen(other) && !handedOff(other) {
				return &violation{ruleOneOpen, fmt.Sprintf("began the handed off %s again while %s was open", id, otherID)}
			}
		}
		return nil
	}
	if _, found := previous.executions[takeover]; takeover != "" && !found {
		return &violation{ruleOneOpen, "--takeover-from named no execution of the task"}
	}
	for otherID, other := range previous.executions {
		if !isOpen(other) {
			continue
		}
		switch {
		case handedOff(other):
			w.stats["began beside a handed off attempt"]++
		case otherID == takeover:
			w.stats["began by takeover"]++
		default:
			return &violation{ruleOneOpen, fmt.Sprintf("began %s while %s was open", id, otherID)}
		}
	}
	return nil
}

func isOpen(e store.Execution) bool {
	return e.Lifecycle != "finished" && e.Lifecycle != "stopped" && e.ExternalCompletion == nil &&
		e.HandoffDisposition == nil && e.ArchiveState != "complete"
}

// staleProbe is the same write under a new operation ID and the next revision.
// Only the revision check can tell it from a command that would succeed.
func (w *world) staleProbe(args []string, step int) []string {
	at := slices.Index(args, "--expected-revision")
	if at < 0 {
		return nil
	}
	probe := slices.Clone(args)
	probe[at+1] = strconv.FormatUint(targetOf(args, w.current).revision+1, 10)
	for _, flag := range []string{"--operation-id", "--idempotency-key"} {
		if i := slices.Index(probe, flag); i >= 0 {
			probe[i+1] = fmt.Sprintf("probe%d", step)
		}
	}
	return probe
}

// revisionTarget is the record whose revision a command's --expected-revision
// names, as stored in records.
type revisionTarget struct {
	key                 string
	revision            uint64
	completed, archived bool
	facts               string
}

func targetOf(args []string, records storeRecords) revisionTarget {
	encode := func(value any) string {
		data, _ := json.Marshal(value)
		return string(data)
	}
	verb := commandVerb(args)
	id := ""
	for _, word := range args[1:] {
		if word == managedTask || word == externalTask {
			id = word
			break
		}
	}
	task := records.tasks[id]
	ofExecution := func(executionID string) revisionTarget {
		execution := task.executions[executionID]
		execution.Receipts = nil
		return revisionTarget{id + "/execution/" + executionID, execution.Revision, execution.ExternalCompletion != nil, execution.ArchiveState == "complete", encode(execution)}
	}
	ofResource := func(resourceID string) revisionTarget {
		resource := task.resources[resourceID]
		resource.Receipts = nil
		return revisionTarget{id + "/resource/" + resourceID, resource.Revision, false, resource.ArchiveState == "complete", encode(resource)}
	}
	switch verb {
	case "execution handoff", "execution finish", "execution observe":
		return ofExecution(wordAfter(args, id))
	case "external execution archive":
		return ofExecution(wordAfter(args, id))
	case "repair":
		return ofExecution(flagValue(args, "--execution-id"))
	case "external resource create":
		return ofResource(flagValue(args, "--resource-id"))
	case "external resource archive":
		return ofResource(wordAfter(args, id))
	case "disposition":
		manifest := task.manifest
		return revisionTarget{key: id + "/disposition", revision: manifest.DispositionRevision, facts: encode([]any{manifest.Disposition, manifest.DispositionReason, manifest.DispositionRevision})}
	case "checkpoint write":
		return revisionTarget{key: id + "/checkpoint", revision: task.checkpoint.Revision, facts: encode([]any{task.checkpoint.Revision, task.checkpoint.NextAction})}
	default:
		manifest := task.manifest
		manifest.Receipts = ""
		return revisionTarget{id + "/task", manifest.Revision, manifest.ExternalCompletion != nil, manifest.ArchiveState == "complete", encode(manifest)}
	}
}

func (w *world) checkRevision(args []string, ok bool, before, after storeRecords) *violation {
	target := targetOf(args, before)
	operation := flagValue(args, "--operation-id") + flagValue(args, "--idempotency-key")
	receipt := target.key + "|" + operation
	expected := flagValue(args, "--expected-revision")
	// Resource creation reads revision 0 as no expectation.
	omitted := expected == "" || commandVerb(args) == "external resource create" && expected == "0"
	stale := !omitted && expected != strconv.FormatUint(target.revision, 10)
	replay := operation != "" && w.acknowledged[receipt]
	if ok && operation != "" {
		w.acknowledged[receipt] = true
	}
	if !stale {
		return nil
	}
	if !ok {
		w.stats["refused a stale write"]++
		return nil
	}
	verb := commandVerb(args)
	redeclared := strings.HasSuffix(verb, "finish") && target.completed || strings.HasSuffix(verb, "archive") && target.archived
	if !replay && !redeclared {
		return &violation{ruleStale, fmt.Sprintf("%s was at revision %d, expected %s", target.key, target.revision, expected)}
	}
	if targetOf(args, after).facts != target.facts {
		return &violation{ruleStale, fmt.Sprintf("a stale replay changed %s", target.key)}
	}
	w.stats["accepted a stale replay"]++
	return nil
}

// The known gaps, counted so that the walks fail once one is closed.
const (
	gapTerminalCreate = "used the exception for execution create on a terminal task"
	gapBeginResidue   = "used the exception for a task left by a refused begin"
)

// knownBeginResidue allows one known gap: `task begin` creates the task before
// it validates the execution, so a refused first attempt leaves a new task with
// no execution. Remove this exception when begin refuses without writing.
func (w *world) knownBeginResidue(args []string, before, after storeRecords) bool {
	if commandVerb(args) != "begin" || before.tasks[args[2]].exists {
		return false
	}
	// Nothing outside the new task may differ. Its parent directory appears
	// with the first task.
	tasks := filepath.Join(w.state.Root(), "tasks")
	own := filepath.Join(tasks, args[2])
	outside := func(files map[string]string) map[string]string {
		kept := map[string]string{}
		for path, data := range files {
			if path != tasks && path != own && !strings.HasPrefix(path, own+string(filepath.Separator)) {
				kept[path] = data
			}
		}
		return kept
	}
	if !equalFiles(outside(before.files), outside(after.files)) {
		return false
	}
	task := after.tasks[args[2]]
	return task.exists && len(task.executions) == 0 && len(task.resources) == 0 && task.manifest.Condition == "none"
}

func terminal(manifest store.Manifest) bool {
	return manifest.Lifecycle == "finished" || manifest.ExternalCompletion != nil || manifest.ArchiveState == "complete"
}

func equalFiles(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for path, data := range a {
		if other, found := b[path]; !found || other != data {
			return false
		}
	}
	return true
}

func differences(before, after map[string]string) string {
	var changed []string
	for path, data := range after {
		if old, found := before[path]; !found || old != data {
			changed = append(changed, "\n"+path+"\n  before: "+old+"\n  after:  "+data)
		}
	}
	for path := range before {
		if _, found := after[path]; !found {
			changed = append(changed, "\nremoved "+path)
		}
	}
	slices.Sort(changed)
	return strings.Join(changed, "")
}

// commandVerb returns the command words between "task" and the first ID or flag.
func commandVerb(args []string) string {
	words := 1
	switch args[1] {
	case "execution", "resource", "checkpoint":
		words = 2
	case "external":
		words = 2
		if args[2] == "resource" || args[2] == "execution" {
			words = 3
		}
	}
	return strings.Join(args[1:1+words], " ")
}

func wordAfter(args []string, word string) string {
	if i := slices.Index(args, word); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

func flagValue(args []string, flag string) string { return wordAfter(args, flag) }

// shrink drops commands while the same rule still breaks on a fresh store.
func shrink(t *testing.T, history [][]string, found *violation) ([][]string, *violation) {
	t.Helper()
	broken := func(commands [][]string) (int, *violation) {
		w := newWorld(t, map[string]int{})
		defer func() {
			if err := os.RemoveAll(w.state.Root()); err != nil {
				t.Error(err)
			}
		}()
		for i, args := range commands {
			if v := w.step(args); v != nil {
				if v.rule == found.rule {
					return i + 1, v
				}
				break
			}
		}
		return 0, nil
	}
	for changed := true; changed; {
		changed = false
		for i := len(history) - 1; i >= 0; i-- {
			if i >= len(history) {
				continue
			}
			candidate := slices.Delete(slices.Clone(history), i, i+1)
			if length, v := broken(candidate); v != nil {
				history, found, changed = candidate[:length], v, true
			}
		}
	}
	return history, found
}

func walk(t *testing.T, data []byte, stats map[string]int) {
	t.Helper()
	w := newWorld(t, stats)
	c := &choices{data}
	var history [][]string
	// run executes one command and stops the walk with a replay if it breaks a
	// rule. It reports whether the command succeeded.
	run := func(args []string) bool {
		history = append(history, args)
		accepted := w.stats["ok "+commandVerb(args)]
		if found := w.step(args); found != nil {
			shortest, last := shrink(t, history, found)
			var replay strings.Builder
			replay.WriteString("\n  export XDG_STATE_HOME=$(mktemp -d)")
			for _, command := range shortest {
				replay.WriteString("\n  akagent")
				for _, word := range command {
					if strings.Contains(word, " ") {
						word = strconv.Quote(word)
					}
					replay.WriteString(" " + word)
				}
			}
			t.Fatalf("broken rule: %s\n%s\nreplay on an empty store:%s", last.rule, last.detail, replay.String())
		}
		return w.stats["ok "+commandVerb(args)] > accepted
	}
	for step := 0; len(c.data) > 0 && step < stepsPerWalk; step++ {
		args := w.next(c, step)
		probe := w.staleProbe(args, step)
		if probe != nil {
			run(probe)
		}
		if run(args) && probe != nil {
			stats["probed "+commandVerb(args)]++
		}
	}
}

func TestLifecycleSequences(t *testing.T) {
	stats := map[string]int{}
	walks := uint64(seededWalks)
	_, inMemory := storeDir(t)
	if !inMemory || testing.Short() {
		walks = diskWalks
	}
	ran := uint64(0)
	for seed := range walks {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			ran++
			walk(t, seededChoices(seed), stats)
		})
		if t.Failed() {
			return
		}
	}
	// Fewer walks than all of them, as when -run selects a seed to replay,
	// cannot reach every state.
	if ran != seededWalks {
		return
	}
	// The rules hold vacuously unless the walks reach the states they guard.
	wanted := []string{
		"refused", "refused a stale write", "accepted a stale replay", "new execution attempted on a terminal task",
		"began by takeover", "began beside a handed off attempt", gapTerminalCreate, gapBeginResidue,
	}
	// Each guarded write succeeded after its stale probe, so the probe reached
	// the revision check.
	for _, verb := range []string{
		"disposition", "repair", "checkpoint write", "execution handoff", "execution finish", "execution observe",
		"external finish", "external archive", "external resource create", "external resource archive",
		"external execution archive",
	} {
		wanted = append(wanted, "probed "+verb)
	}
	for _, verb := range []string{
		"begin", "create", "deliver", "finish", "archive", "publish", "disposition", "update", "repair",
		"checkpoint write", "resource create", "resource archive",
		"execution create", "execution publish", "execution handoff", "execution finish", "execution archive", "execution observe",
		"external create", "external finish", "external archive", "external resource create", "external resource archive",
		"external execution create", "external execution archive",
	} {
		wanted = append(wanted, "ok "+verb)
	}
	for _, key := range wanted {
		if stats[key] == 0 {
			t.Errorf("the seeded walks never reached: %s", key)
		}
	}
}

func FuzzLifecycleSequences(f *testing.F) {
	f.Add(seededChoices(seededWalks))
	f.Fuzz(func(t *testing.T, data []byte) { walk(t, data, map[string]int{}) })
}
