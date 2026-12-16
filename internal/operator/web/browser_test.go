//go:build darwin || linux

package web

// These tests drive the real page in headless Chrome over the DevTools pipe,
// with real key events. They cover what only a browser can show: the key
// handling and whether the CSP and the renderer keep card text inert. They are
// skipped with -short and where no Chrome is installed; CI's Ubuntu image has
// one.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
)

func findChrome() string {
	if path := os.Getenv("AKAGENT_TEST_CHROME"); path != "" {
		return path
	}
	if runtime.GOOS == "darwin" {
		path := "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
		if _, err := os.Stat(path); err == nil {
			return path
		}
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return ""
}

type cdpReply struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type browser struct {
	t       *testing.T
	in      *os.File
	session string

	mu      sync.Mutex
	next    int
	waiting map[int]chan cdpReply
	dialogs []string
}

func startBrowser(t *testing.T) *browser {
	t.Helper()
	if testing.Short() {
		t.Skip("browser test skipped with -short")
	}
	chrome := findChrome()
	if chrome == "" {
		t.Skip("no Chrome or Chromium found; set AKAGENT_TEST_CHROME to run the browser tests")
	}
	// Chrome reads commands on fd 3 and writes replies on fd 4.
	commandR, commandW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	replyR, replyW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	profile, err := os.MkdirTemp("", "akagent-web-test-")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	cmd := exec.CommandContext(ctx, chrome, "--headless=new", "--remote-debugging-pipe", "--no-first-run", "--no-default-browser-check", "--no-sandbox", "--disable-gpu", "--disable-dev-shm-usage", "--disable-background-networking", "--disable-component-update", "--disable-sync", "--use-mock-keychain", "--password-store=basic", "--window-size=1280,900", "--user-data-dir="+profile, "about:blank")
	cmd.ExtraFiles = []*os.File{commandR, replyW}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	_ = commandR.Close()
	_ = replyW.Close()
	b := &browser{t: t, in: commandW, waiting: map[int]chan cdpReply{}}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		_ = commandW.Close()
		_ = replyR.Close()
		// Chrome's children can hold the profile for a moment after it exits.
		for i := 0; i < 20 && os.RemoveAll(profile) != nil; i++ {
			time.Sleep(100 * time.Millisecond)
		}
	})
	go func() {
		reader := bufio.NewReader(replyR)
		for {
			raw, err := reader.ReadBytes(0)
			if err != nil {
				return
			}
			var msg cdpReply
			if json.Unmarshal(raw[:len(raw)-1], &msg) != nil {
				continue
			}
			b.mu.Lock()
			if msg.Method == "Page.javascriptDialogOpening" {
				b.dialogs = append(b.dialogs, string(msg.Params))
			}
			ch := b.waiting[msg.ID]
			delete(b.waiting, msg.ID)
			b.mu.Unlock()
			if ch != nil {
				ch <- msg
			}
		}
	}()
	var target struct {
		TargetID string `json:"targetId"`
	}
	b.call("Target.createTarget", map[string]any{"url": "about:blank"}, &target)
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	b.call("Target.attachToTarget", map[string]any{"targetId": target.TargetID, "flatten": true}, &attached)
	b.session = attached.SessionID
	b.call("Page.enable", nil, nil)
	return b
}

func (b *browser) call(method string, params map[string]any, out any) {
	b.t.Helper()
	b.mu.Lock()
	b.next++
	id := b.next
	ch := make(chan cdpReply, 1)
	b.waiting[id] = ch
	b.mu.Unlock()
	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if b.session != "" {
		msg["sessionId"] = b.session
	}
	data, err := json.Marshal(msg)
	if err != nil {
		b.t.Fatal(err)
	}
	if _, err := b.in.Write(append(data, 0)); err != nil {
		b.t.Fatalf("%s: %v", method, err)
	}
	select {
	case reply := <-ch:
		if reply.Error != nil {
			b.t.Fatalf("%s: %s", method, reply.Error.Message)
		}
		if out != nil {
			if err := json.Unmarshal(reply.Result, out); err != nil {
				b.t.Fatalf("%s: %v", method, err)
			}
		}
	case <-time.After(45 * time.Second):
		b.t.Fatalf("%s: no reply from Chrome", method)
	}
}

func (b *browser) eval(expression string) string {
	b.t.Helper()
	var out struct {
		Result struct {
			Value any `json:"value"`
		} `json:"result"`
	}
	b.call("Runtime.evaluate", map[string]any{"expression": expression, "returnByValue": true}, &out)
	return fmt.Sprint(out.Result.Value)
}

func (b *browser) waitFor(what, expression string) {
	b.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for b.eval(expression) != "true" {
		if time.Now().After(deadline) {
			b.t.Fatalf("timed out waiting for %s\npage says:\n%s", what, b.eval("document.body ? document.body.innerText : ''"))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// press sends one real key press. modifiers is the DevTools bit set; 4 is ⌘.
func (b *browser) press(key string, modifiers int) {
	b.t.Helper()
	down := map[string]any{"type": "keyDown", "key": key, "modifiers": modifiers}
	up := map[string]any{"type": "keyUp", "key": key, "modifiers": modifiers}
	switch key {
	case "Enter":
		for _, e := range []map[string]any{down, up} {
			e["code"], e["windowsVirtualKeyCode"] = "Enter", 13
		}
		if modifiers == 0 {
			down["text"] = "\r"
		}
	case "Escape":
		for _, e := range []map[string]any{down, up} {
			e["code"], e["windowsVirtualKeyCode"] = "Escape", 27
		}
	default:
		down["text"] = key
	}
	b.call("Input.dispatchKeyEvent", down, nil)
	b.call("Input.dispatchKeyEvent", up, nil)
}

func (b *browser) typeText(text string) {
	b.t.Helper()
	b.call("Input.insertText", map[string]any{"text": text}, nil)
}

const banner = `document.getElementById('banner').hidden ? '' : document.getElementById('banner-text').textContent`

func (b *browser) showing(title string) {
	b.t.Helper()
	quoted, _ := json.Marshal(title)
	b.waitFor("the card "+title, `!document.getElementById('stack').hidden && document.getElementById('title').textContent === `+string(quoted))
	// Past the page's guard against the Enter that sent the previous card.
	time.Sleep(450 * time.Millisecond)
}

func (b *browser) says(text string) {
	b.t.Helper()
	quoted, _ := json.Marshal(text)
	b.waitFor("the banner to say "+text, `(`+banner+`).includes(`+string(quoted)+`)`)
}

// openPage serves f and opens its launch address in Chrome.
func openPage(t *testing.T, f *fixture) *browser {
	t.Helper()
	b := startBrowser(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := f.srv.Run(ctx); err != nil {
			t.Error(err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	b.call("Page.navigate", map[string]any{"url": f.srv.LaunchURL()}, nil)
	return b
}

func waitReply(t *testing.T, f *fixture, id, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(f.reply(id), want) {
		if time.Now().After(deadline) {
			t.Fatalf("the agent did not receive %s; got %q", want, f.reply(id))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Safety: nobody approves by reflex.
func TestBrowserApprovalNeedsY(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", approval())
	b := openPage(t, f)
	b.showing("Delete the old exports?")

	b.press("Enter", 0)
	time.Sleep(400 * time.Millisecond)
	f.untouched(id)

	b.press("1", 0)
	f.untouched(id)
	b.press("Enter", 0)
	b.waitFor("the confirm", `!document.getElementById('confirm').hidden`)
	f.untouched(id)

	for i := 0; i < 3; i++ {
		b.press("Enter", 0)
		b.press("Enter", 4)
	}
	// Even with the Confirm button focused, Enter does not press it.
	b.eval(`document.getElementById('confirm-yes').focus()`)
	b.press("Enter", 0)
	time.Sleep(700 * time.Millisecond)
	f.untouched(id)

	b.press("Escape", 0)
	b.waitFor("the confirm to close", `document.getElementById('confirm').hidden`)
	b.press("y", 0)
	time.Sleep(400 * time.Millisecond)
	f.untouched(id)

	b.press("Enter", 0)
	b.waitFor("the confirm again", `!document.getElementById('confirm').hidden`)
	b.press("y", 0)
	waitReply(t, f, id, `"choice":"one"`)
	b.waitFor("the empty page", `!document.getElementById('empty').hidden`)
}

// Safety: card text does not run.
func TestBrowserCardTextStaysInert(t *testing.T) {
	f := newFixture(t)
	src := strings.Join(hostileCards, "\n\n") + "\n\n![svg](s.svg)\n"
	card := f.snapshot("hostile", src, map[string]string{"s.svg": `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 9 9" onload="alert(1)"><script>alert(1)</script><rect width="9" height="9"/></svg>`})
	env := poll(`<img src=x onerror=alert(1)> in a title`)
	env.Options[0].Label = `<script>alert(1)</script>`
	env.Detail = `<svg onload=alert(1)>`
	f.ask(card, env)
	b := openPage(t, f)
	b.showing(`<img src=x onerror=alert(1)> in a title`)
	b.press("o", 0)
	time.Sleep(time.Second)
	if n := b.eval(`document.querySelectorAll('script').length`); n != "1" {
		t.Fatalf("%s script elements on the page, want only its own", n)
	}
	if n := b.eval(`document.querySelectorAll('.card iframe, .card object, .card embed, .card form, .card meta, .card base, .card style, .card svg, .card [onerror], .card [onload], .side script').length`); n != "0" {
		t.Fatalf("card text produced %s forbidden elements", n)
	}
	if got := b.eval(`document.querySelector('.option .label').textContent`); got != `<script>alert(1)</script>` {
		t.Fatalf("the option label was not drawn as text: %q", got)
	}
	// An injected handler would be stopped by the CSP even if markup got in.
	b.eval(`document.getElementById('body').insertAdjacentHTML('beforeend', '<img id="probe" src="data:image/png;base64,AA" onerror="window.pwned = 1">')`)
	time.Sleep(500 * time.Millisecond)
	if got := b.eval(`String(window.pwned)`); got != "undefined" {
		t.Fatal("the CSP let an inline event handler run")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.dialogs) != 0 {
		t.Fatalf("card content opened a dialog: %v", b.dialogs)
	}
}

func TestBrowserPicksSendsNotesAndDismisses(t *testing.T) {
	f := newFixture(t)
	first := poll("Which day?")
	first.Urgency = "now"
	day := f.ask("", first)
	many := poll("Which pages?")
	many.Type, many.Urgency = "multi", "high"
	pages := f.ask("", many)
	name := f.ask("", operator.Envelope{Type: "text", Title: "What name?"})
	last := poll("Order paper?")
	last.Urgency = "low"
	paper := f.ask("", last)

	b := openPage(t, f)
	b.showing("Which day?")
	if got := b.eval(`location.href`); got != f.srv.URL() {
		t.Fatalf("the ticket stayed in the address bar: %s", got)
	}
	b.press("2", 0)
	time.Sleep(300 * time.Millisecond)
	f.untouched(day) // one key picks and sends nothing
	b.press("n", 0)
	b.typeText("after lunch")
	b.press("Enter", 4)
	waitReply(t, f, day, `"choice":"two","note":"after lunch"`)

	b.showing("Which pages?")
	b.press("1", 0)
	b.press("2", 0)
	b.press("Enter", 0)
	waitReply(t, f, pages, `"choices":["one","two"]`)

	b.showing("What name?")
	b.press("i", 0)
	b.typeText("akmac")
	b.press("Enter", 4)
	waitReply(t, f, name, `"text":"akmac"`)

	b.showing("Order paper?")
	b.press("x", 0)
	b.waitFor("the dismiss confirm", `!document.getElementById('confirm').hidden`)
	b.press("Enter", 0)
	time.Sleep(500 * time.Millisecond)
	f.untouched(paper)
	b.press("y", 0)
	waitReply(t, f, paper, `"dismissed":true`)
	b.waitFor("the empty page", `!document.getElementById('empty').hidden`)

	// A later arrival appears by itself, and a notice closes with Enter.
	note := f.ask("", operator.Envelope{Type: "ack", Title: "Battery is low"})
	b.showing("Battery is low")
	b.press("Enter", 0)
	b.waitFor("the empty page again", `!document.getElementById('empty').hidden`)
	if outcome, err := f.svc.Outcome(note); err != nil || outcome != operator.OutcomeClosed {
		t.Fatalf("the notice is %q, %v", outcome, err)
	}
}

func TestBrowserSaysWhyACardCannotBeAnswered(t *testing.T) {
	f := newFixture(t)
	env := poll("Ship on Friday?")
	env.Urgency = "now"
	changed := f.ask("", env)
	withdrawn := poll("Buy a disk?")
	withdrawn.Urgency = "high"
	gone := f.ask("", withdrawn)
	closed := f.ask("", poll("Keep the logs?"))
	late := poll("Join the call?")
	late.Urgency = "low"
	late.Expires = f.now.Add(time.Hour).Format(time.RFC3339)
	f.ask("", late)

	b := openPage(t, f)
	b.showing("Ship on Friday?")
	b.press("1", 0)
	env.Title = "Ship on Friday and delete the bucket?"
	f.revise(changed, "", env)
	b.says("The agent changed this card while you were reading it. Nothing was sent.")
	f.untouched(changed)
	b.press("Enter", 0)
	b.showing("Ship on Friday and delete the bucket?")
	// The pick made for the old text is gone, so Enter sends nothing.
	b.press("Enter", 0)
	time.Sleep(500 * time.Millisecond)
	f.untouched(changed)

	b.press("j", 0)
	b.showing("Buy a disk?")
	if _, err := f.svc.Withdraw(operator.WithdrawInput{From: "agent:a", AskID: gone}); err != nil {
		t.Fatal(err)
	}
	b.says("The agent withdrew this card. Nothing was sent.")
	b.press("Enter", 0)
	b.showing("Ship on Friday and delete the bucket?")

	b.press("j", 0)
	b.showing("Keep the logs?")
	if _, err := f.svc.Answer(operator.AnswerInput{ID: closed, Choice: "two"}); err != nil {
		t.Fatal(err)
	}
	b.says("This card was already answered or dismissed somewhere else.")
	b.press("Enter", 0)
	b.showing("Ship on Friday and delete the bucket?")

	b.press("j", 0)
	b.showing("Join the call?")
	f.advance(2 * time.Hour)
	b.says("This card expired. Nothing was sent from here.")
	b.press("Enter", 0)
	b.showing("Ship on Friday and delete the bucket?")
}

func TestBrowserEditedCardFile(t *testing.T) {
	f := newFixture(t)
	card := f.snapshot("s1", "Ship on Friday\n", nil)
	id := f.ask(card, poll("Ship?"))
	b := openPage(t, f)
	b.showing("Ship?")
	f.write(card, "Ship on Friday AND delete the old bucket\n")
	b.says("The agent changed this card while you were reading it. Nothing was sent.")
	b.press("Enter", 0)
	b.says("was edited after the agent sent it, without a revision, so it cannot be answered")
	b.press("1", 0)
	b.press("Enter", 0)
	time.Sleep(500 * time.Millisecond)
	f.untouched(id)
	b.press("x", 0)
	b.waitFor("the dismiss confirm", `!document.getElementById('confirm').hidden`)
	b.press("y", 0)
	waitReply(t, f, id, `"dismissed":true`)
}

// holdReplies lets a test act while an answer or a dismissal is in flight:
// after hold, the page does not see the server's reply to the next one until
// release is called.
func (b *browser) hold() {
	b.t.Helper()
	b.eval(`(() => {
  if (!window.holdInstalled) {
    window.holdInstalled = true;
    const real = window.fetch.bind(window);
    window.fetch = async (path, init) => {
      const r = await real(path, init);
      if (window.holding && /^\/api\/(answer|dismiss)$/.test(String(path))) {
        window.holding = false;
        await new Promise(done => { window.held = done; });
      }
      return r;
    };
  }
  window.holding = true;
  window.held = null;
})()`)
}

func (b *browser) waitHeld() {
	b.t.Helper()
	b.waitFor("the request to be in flight", `!!window.held`)
}

func (b *browser) release() {
	b.t.Helper()
	b.eval(`window.held(); window.held = null`)
}

func (b *browser) click(selector string) {
	b.t.Helper()
	quoted, _ := json.Marshal(selector)
	b.eval(`document.querySelector(` + string(quoted) + `).click()`)
}

// stays checks, after giving the page time to do otherwise, that expression
// still holds.
func (b *browser) stays(what, expression string) {
	b.t.Helper()
	time.Sleep(700 * time.Millisecond)
	if b.eval(expression) != "true" {
		b.t.Fatalf("%s\npage says:\n%s", what, b.eval("document.body.innerText"))
	}
}

func titled(title string) string {
	quoted, _ := json.Marshal(title)
	return `document.getElementById('title').textContent === ` + string(quoted)
}

const confirmUp = `!document.getElementById('confirm').hidden`

// Safety: a confirmation is only ever shown over the card it will answer.
func TestBrowserConfirmationStaysWithItsCard(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", approval())
	paper := poll("Order paper?")
	paper.Options[0].Label, paper.Options[1].Label = "A ream", "A box"
	other := f.ask("", paper)
	b := openPage(t, f)
	b.showing("Delete the old exports?")

	b.press("1", 0)
	b.hold()
	b.press("Enter", 0)
	b.waitHeld()
	b.click(".dot:nth-child(2)")
	b.stays("another card was opened while an answer was in flight", titled("Delete the old exports?"))

	b.release()
	b.waitFor("the confirm", confirmUp)
	b.click(".dot:nth-child(2)")
	b.stays("another card was opened under a pending confirmation", confirmUp+` && `+titled("Delete the old exports?"))
	if got := b.eval(`document.getElementById('confirm-text').textContent`); got != "First" {
		t.Fatalf("the confirmation describes %q, and y would send First", got)
	}
	b.press("y", 0)
	waitReply(t, f, id, `"choice":"one"`)

	// The queue is free again afterwards.
	b.showing("Order paper?")
	f.untouched(other)
}

// Safety: what the confirmation says is what y sends, note included.
func TestBrowserNoteIsFrozenWhileSendingAndConfirming(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", approval())
	b := openPage(t, f)
	b.showing("Delete the old exports?")

	b.press("1", 0)
	b.press("n", 0)
	b.typeText("keep June")
	b.hold()
	b.press("Enter", 4)
	b.waitHeld()
	b.typeText(" and delete July")
	if got := b.eval(`document.getElementById('note').value`); got != "keep June" {
		t.Fatalf("the note changed to %q while it was being sent", got)
	}
	b.release()
	b.waitFor("the confirm", confirmUp)
	if got := b.eval(`document.getElementById('confirm-text').textContent`); got != "First · with your note: “keep June”" {
		t.Fatalf("the confirmation says %q", got)
	}
	b.eval(`document.getElementById('note').focus()`)
	b.typeText(" and July")
	if got := b.eval(`document.getElementById('note').value`); got != "keep June" {
		t.Fatalf("the note changed to %q under the confirmation", got)
	}

	// Going back gives the note back for editing.
	b.eval(`document.activeElement.blur()`)
	b.press("Escape", 0)
	b.waitFor("the confirm to close", `document.getElementById('confirm').hidden`)
	b.eval(`(() => { const n = document.getElementById('note'); n.focus(); n.setSelectionRange(n.value.length, n.value.length); })()`)
	b.typeText(" only")
	b.press("Enter", 4)
	b.waitFor("the confirm again", confirmUp)
	b.eval(`document.activeElement && document.activeElement.blur()`)
	b.press("y", 0)
	waitReply(t, f, id, `"note":"keep June only"`)
}

// A free-text answer is locked the same way.
func TestBrowserTextAnswerIsFrozenWhileSending(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", operator.Envelope{Type: "text", Title: "What name?"})
	b := openPage(t, f)
	b.showing("What name?")

	b.press("i", 0)
	b.typeText("akmac")
	b.hold()
	b.press("Enter", 4)
	b.waitHeld()
	b.typeText("-2")
	if got := b.eval(`document.getElementById('text').value`); got != "akmac" {
		t.Fatalf("the answer changed to %q while it was being sent", got)
	}
	b.release()
	waitReply(t, f, id, `"text":"akmac"`)
}

// Once y is pressed the answer is on its way, so going back would be a lie.
func TestBrowserCannotGoBackFromAConfirmationThatIsSending(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", approval())
	b := openPage(t, f)
	b.showing("Delete the old exports?")

	b.press("1", 0)
	b.press("Enter", 0)
	b.waitFor("the confirm", confirmUp)
	b.hold()
	b.press("y", 0)
	b.waitHeld()
	b.press("Escape", 0)
	b.stays("Esc took the confirmation down while its answer was being sent", confirmUp)
	b.click("#confirm-no")
	b.stays("Go back took the confirmation down while its answer was being sent", confirmUp)
	b.release()
	waitReply(t, f, id, `"choice":"one"`)
}

// The banner's button redraws the card, so it waits for a submission too.
func TestBrowserBannerWaitsForASubmission(t *testing.T) {
	f := newFixture(t)
	card := f.snapshot("s1", "Ship on Friday\n", nil)
	env := poll("Ship?")
	env.Blocking = true
	id := f.ask(card, env)
	f.write(card, "Ship on Friday, edited\n")
	b := openPage(t, f)
	b.showing("Ship?")
	b.says("without a revision, so it cannot be answered")

	b.hold()
	b.press("x", 0)
	b.waitHeld()
	env.Title = "Ship, and delete the bucket?"
	f.revise(id, card, env)
	b.click("#banner-button")
	b.stays("the banner redrew the card while a dismissal was in flight", titled("Ship?"))
	b.release()
	f.untouched(id)
}

// The second click of a double click lands on whatever the first one brought up.
func TestBrowserDoubleClickAnswersOnce(t *testing.T) {
	f := newFixture(t)
	first := operator.Envelope{Type: "ack", Title: "Battery is low", Urgency: "now"}
	one := f.ask("", first)
	two := f.ask("", operator.Envelope{Type: "ack", Title: "Disk is nearly full", Urgency: "low"})
	b := openPage(t, f)
	b.showing("Battery is low")

	click := func(detail int) {
		b.eval(fmt.Sprintf(`document.getElementById('send').dispatchEvent(new MouseEvent('click', {bubbles: true, detail: %d}))`, detail))
	}
	click(1)
	b.showing("Disk is nearly full")
	if outcome, err := f.svc.Outcome(one); err != nil || outcome != operator.OutcomeClosed {
		t.Fatalf("the first notice is %q, %v", outcome, err)
	}
	click(2)
	time.Sleep(700 * time.Millisecond)
	f.untouched(two)

	// Confirm is the same: only a click of its own confirms.
	id := f.ask("", approval())
	b.waitFor("the approval in the queue", `document.querySelectorAll('.dot').length === 2`)
	b.click(".dot:nth-child(1)")
	b.showing("Delete the old exports?")
	b.press("1", 0)
	b.press("Enter", 0)
	b.waitFor("the confirm", confirmUp)
	b.eval(`document.getElementById('confirm-yes').dispatchEvent(new MouseEvent('click', {bubbles: true, detail: 2}))`)
	time.Sleep(700 * time.Millisecond)
	f.untouched(id)
	b.press("y", 0)
	waitReply(t, f, id, `"choice":"one"`)
}

// Safety: a pick is for the text it was made on, however the operator gets back
// to the card.
func TestBrowserPickDoesNotFollowARevision(t *testing.T) {
	f := newFixture(t)
	env := poll("What about the old exports?")
	env.Urgency = "now"
	env.Options[0].Label = "Keep them"
	id := f.ask("", env)
	f.ask("", poll("Order paper?"))
	b := openPage(t, f)
	b.showing("What about the old exports?")

	b.press("1", 0)
	b.press("n", 0)
	b.typeText("after the backup")
	b.press("Escape", 0)
	b.press("j", 0)
	b.showing("Order paper?")

	// Coming back to the same text keeps the pick.
	b.press("k", 0)
	b.showing("What about the old exports?")
	if got := b.eval(`document.querySelectorAll('.option.picked').length`); got != "1" {
		t.Fatalf("%s options picked on coming back to an unchanged card, want 1", got)
	}

	b.press("j", 0)
	b.showing("Order paper?")
	env.Options[0].Label = "Delete them"
	f.revise(id, "", env)
	b.press("k", 0)
	b.showing("What about the old exports?")
	b.waitFor("the new label", `document.querySelector('.option .label').textContent === 'Delete them'`)
	if got := b.eval(`document.querySelectorAll('.option.picked').length`); got != "0" {
		t.Fatalf("%s options picked on a revised card, want none", got)
	}
	b.press("Enter", 0)
	time.Sleep(700 * time.Millisecond)
	f.untouched(id)
	if got := b.eval(`document.getElementById('note').value`); got != "after the backup" {
		t.Fatalf("the typed note was not kept: %q", got)
	}
}

// The same holds when only the card file changed, on an ask with no recorded
// card digest.
func TestBrowserPickDoesNotFollowAnEditedCardFile(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.root, "card-snapshots", "late")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	card := filepath.Join(dir, "card.md")
	env := poll("What about the old exports?")
	env.Urgency = "now"
	id := f.ask(card, env)
	f.write(card, "First keeps them.\n")
	f.ask("", poll("Order paper?"))
	b := openPage(t, f)
	b.showing("What about the old exports?")

	b.press("1", 0)
	b.press("j", 0)
	b.showing("Order paper?")
	f.write(card, "First deletes them.\n")
	b.press("k", 0)
	b.showing("What about the old exports?")
	b.waitFor("the new card text", `document.getElementById('body').textContent.includes('deletes')`)
	if got := b.eval(`document.querySelectorAll('.option.picked').length`); got != "0" {
		t.Fatalf("%s options picked on an edited card, want none", got)
	}
	b.press("Enter", 0)
	time.Sleep(700 * time.Millisecond)
	f.untouched(id)
}
