package app

import (
	"encoding/json"
	"strings"
	"testing"
)

func opNotice(t *testing.T) string {
	t.Helper()
	r := runCommand(t, []string{"operator", "ask", "--from", "agent:one", "--type", "ack", "--title", "Notice", "--format", "json"})
	return jsonOf(t, r)["id"].(string)
}

func TestOperatorAnswerAndDismissWithComments(t *testing.T) {
	setupOperatorTest(t)
	ack := opNotice(t)
	ship := jsonOf(t, opAsk(t, "agent:one", "Ship?", "--dedupe", "s"))["id"].(string)
	if list := opList(t); list["answer_comments"] != true {
		t.Fatalf("list lacks answer_comments: %v", list)
	}
	reply := func(id string) string {
		t.Helper()
		r := runCommand(t, []string{"message", "read", id, "--inbox", "agent:one", "--format", "json"})
		if r.code != 0 {
			t.Fatal(r.stdout)
		}
		return r.stdout
	}

	for _, bad := range []string{
		`not json`, `null`, `["q","t"]`, `{"quote":"q","text":"t","line":"3"}`, `{"Quote":"q","text":"t"}`,
		`{"quote":"q","text":1}`, `{"quote":"q","text":"t"} {}`, `{"quote":"q"}`, `{"quote":" ","text":"t"}`,
	} {
		for _, args := range [][]string{{"answer", ship, "--choice", "y"}, {"dismiss", ship}} {
			r := runCommand(t, append(append([]string{"operator"}, args...), "--comment", bad))
			if r.code != 2 || !strings.Contains(r.stdout, "usage") {
				t.Fatalf("%s %s: %d %s", args[0], bad, r.code, r.stdout)
			}
		}
	}
	if opList(t)["open"] != float64(2) {
		t.Fatal("a refused reply closed an ask")
	}

	r := runCommand(t, []string{"operator", "answer", ship, "--choice", "y", "--note", "go", "--comment", `{"quote":"on Friday","text":"morning"}`, "--comment", `{"quote":"all hosts","text":"not akmac"}`})
	if r.code != 0 {
		t.Fatal(r.stdout)
	}
	var body struct {
		Choice, Note string
		Comments     []map[string]string
	}
	text := jsonOf(t, runCommand(t, []string{"message", "read", "ans-" + ship, "--inbox", "agent:one", "--format", "json"}))
	raw := strings.TrimPrefix(text["message"].(map[string]any)["text"].(string), "akagent.answer/v1 ")
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatal(err)
	}
	if body.Choice != "y" || body.Note != "go\n\n> on Friday\nComment: morning\n\n> all hosts\nComment: not akmac" || len(body.Comments) != 2 || body.Comments[1]["quote"] != "all hosts" || body.Comments[1]["text"] != "not akmac" {
		t.Fatalf("reply = %+v", body)
	}

	r = runCommand(t, []string{"operator", "dismiss", ack, "--comment", `{"quote":"Notice","text":"seen"}`, "--format", "json"})
	if r.code != 0 || jsonOf(t, r)["replied"] != true {
		t.Fatal(r.stdout)
	}
	if got := reply("dis-" + ack); !strings.Contains(got, "seen") || !strings.Contains(got, "dismissed") {
		t.Fatalf("reply = %s", got)
	}
}

func TestOperatorAckFYIStaysSilent(t *testing.T) {
	setupOperatorTest(t)
	id := opNotice(t)
	if r := runCommand(t, []string{"operator", "answer", id}); r.code != 2 {
		t.Fatal(r.stdout)
	}
	if r := runCommand(t, []string{"operator", "ack-fyi"}); r.code != 0 {
		t.Fatal(r.stdout)
	}
	for _, reply := range []string{"ans-", "dis-"} {
		if r := runCommand(t, []string{"message", "read", reply + id, "--inbox", "agent:one"}); r.code == 0 {
			t.Fatalf("a plain read sent %s", r.stdout)
		}
	}
}
