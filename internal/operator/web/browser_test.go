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
	// The tests mostly wait on the page, and each has its own store, server and
	// Chrome.
	t.Parallel()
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
	case "Tab":
		for _, e := range []map[string]any{down, up} {
			e["code"], e["windowsVirtualKeyCode"] = "Tab", 9
		}
	case "Backspace":
		for _, e := range []map[string]any{down, up} {
			e["code"], e["windowsVirtualKeyCode"] = "Backspace", 8
		}
	case "PageUp", "PageDown", "End", "Home", "ArrowUp", "ArrowDown":
		code := map[string]int{"PageUp": 33, "PageDown": 34, "End": 35, "Home": 36, "ArrowUp": 38, "ArrowDown": 40}[key]
		for _, e := range []map[string]any{down, up} {
			e["code"], e["windowsVirtualKeyCode"] = key, code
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
	settleDown()
}

func (b *browser) says(text string) {
	b.t.Helper()
	quoted, _ := json.Marshal(text)
	b.waitFor("the banner to say "+text, `(`+banner+`).includes(`+string(quoted)+`)`)
	settleDown()
}

// settleDown waits past the moment in which the page ignores input because
// what is on screen has just changed.
func settleDown() { time.Sleep(450 * time.Millisecond) }

// confirms waits for the confirmation to be up and ready for input.
func (b *browser) confirms() {
	b.t.Helper()
	b.waitFor("the confirm", confirmUp)
	settleDown()
}

// openPage serves f and opens its launch address in Chrome.
func openPage(t *testing.T, f *fixture) *browser {
	t.Helper()
	b := startBrowser(t)
	serve(t, f, b)
	return b
}

// serve runs f's server and opens its launch address in b.
func serve(t *testing.T, f *fixture, b *browser) {
	t.Helper()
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
	b.confirms()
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
	settleDown()
	b.press("y", 0)
	time.Sleep(400 * time.Millisecond)
	f.untouched(id)

	b.press("Enter", 0)
	b.confirms()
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
	b.confirms()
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
	b.confirms()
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
	b.confirms()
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
	b.confirms()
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
	settleDown()
	b.eval(`(() => { const n = document.getElementById('note'); n.focus(); n.setSelectionRange(n.value.length, n.value.length); })()`)
	b.typeText(" only")
	b.press("Enter", 4)
	b.confirms()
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
	b.confirms()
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

	click := func(count int) { b.mouseClick("#send", count) }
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
	settleDown()
	b.click(".dot:nth-child(1)")
	b.showing("Delete the old exports?")
	b.press("1", 0)
	b.press("Enter", 0)
	b.confirms()
	b.mouseClick("#confirm-yes", 2)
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

// mouseClick is one real click on the middle of the element: a press and a
// release through Chrome's input pipeline. count is Chrome's click count; 2 is
// the second click of a double click.
func (b *browser) mouseClick(selector string, count int) {
	b.t.Helper()
	x, y := b.centerOf(selector)
	b.mouse("mousePressed", x, y, count)
	b.mouse("mouseReleased", x, y, count)
}

func (b *browser) centerOf(selector string) (x, y float64) {
	b.t.Helper()
	quoted, _ := json.Marshal(selector)
	got := b.eval(`(() => { const r = document.querySelector(` + string(quoted) + `).getBoundingClientRect(); return (r.left + r.width / 2) + ' ' + (r.top + r.height / 2); })()`)
	if _, err := fmt.Sscan(got, &x, &y); err != nil {
		b.t.Fatalf("no position for %s: %q", selector, got)
	}
	return x, y
}

func (b *browser) mouse(kind string, x, y float64, count int) {
	b.t.Helper()
	b.call("Input.dispatchMouseEvent", map[string]any{"type": kind, "x": x, "y": y, "button": "left", "clickCount": count}, nil)
}

// N1. Safety: words typed for one version of a question do not answer another.
// The reviewer's first route: type, leave, the question is revised, come back.
func TestBrowserTextDoesNotAnswerARevisedQuestion(t *testing.T) {
	f := newFixture(t)
	env := operator.Envelope{Type: "text", Title: "Which folder should I delete?", Urgency: "now"}
	id := f.ask("", env)
	f.ask("", poll("Order paper?"))
	b := openPage(t, f)
	b.showing("Which folder should I delete?")

	b.press("i", 0)
	b.typeText("old-exports")
	b.press("Escape", 0)
	b.press("j", 0)
	b.showing("Order paper?")
	env.Title = "Which folder should I keep? I will delete every other one."
	f.revise(id, "", env)
	b.press("k", 0)
	b.showing(env.Title)

	b.press("Enter", 0)
	time.Sleep(700 * time.Millisecond)
	f.untouched(id)
}

// N1, second route: revised on screen, Enter for the banner, Enter again. The
// old words stay unsendable by every route until they are taken back.
func TestBrowserTextDoesNotAnswerAQuestionRevisedOnScreen(t *testing.T) {
	f := newFixture(t)
	env := operator.Envelope{Type: "text", Title: "Which folder should I delete?"}
	id := f.ask("", env)
	b := openPage(t, f)
	b.showing("Which folder should I delete?")

	b.press("i", 0)
	b.typeText("old-exports")
	b.press("Escape", 0)
	env.Title = "Which folder should I keep? I will delete every other one."
	f.revise(id, "", env)
	b.says("The agent changed this card while you were reading it.")
	time.Sleep(450 * time.Millisecond)
	b.press("Enter", 0)
	b.showing(env.Title)

	b.press("Enter", 0)
	time.Sleep(700 * time.Millisecond)
	f.untouched(id)

	// Not with ⌘⏎ from inside the box either, nor with the button.
	b.eval(`document.getElementById('text').focus()`)
	b.press("Enter", 4)
	time.Sleep(500 * time.Millisecond)
	f.untouched(id)
	b.click("#send")
	time.Sleep(500 * time.Millisecond)
	f.untouched(id)
	if got := b.eval(`document.getElementById('send').disabled`); got != "true" {
		t.Fatal("Send is enabled for words typed for the old question")
	}

	// Taking the words back is an explicit act, and then they are sent.
	b.mouseClick("#stale-keep", 1)
	b.waitFor("Send to be enabled", `!document.getElementById('send').disabled`)
	b.eval(`document.getElementById('text').focus()`)
	b.press("Enter", 4)
	waitReply(t, f, id, `"text":"old-exports"`)
}

// N1: editing the words is the other way to make them an answer.
func TestBrowserEditedTextAnswersTheRevisedQuestion(t *testing.T) {
	f := newFixture(t)
	env := operator.Envelope{Type: "text", Title: "Which folder should I delete?"}
	id := f.ask("", env)
	b := openPage(t, f)
	b.showing("Which folder should I delete?")

	b.press("i", 0)
	b.typeText("old-exports")
	b.press("Escape", 0)
	env.Title = "Which folder should I keep?"
	f.revise(id, "", env)
	b.says("The agent changed this card while you were reading it.")
	time.Sleep(450 * time.Millisecond)
	b.press("Enter", 0)
	b.showing(env.Title)
	b.waitFor("Send to wait", `document.getElementById('send').disabled`)

	b.press("i", 0)
	b.typeText("-keep")
	b.press("Enter", 4)
	waitReply(t, f, id, `-keep"`)
}

// N1: a note is typed text too, and it goes with an answer and with a
// dismissal.
func TestBrowserNoteDoesNotFollowARevision(t *testing.T) {
	f := newFixture(t)
	env := poll("Delete the March exports?")
	id := f.ask("", env)
	b := openPage(t, f)
	b.showing("Delete the March exports?")

	b.press("n", 0)
	b.typeText("yes, all of them")
	b.press("Escape", 0)
	env.Title = "Delete the whole bucket?"
	f.revise(id, "", env)
	b.says("The agent changed this card while you were reading it.")
	time.Sleep(450 * time.Millisecond)
	b.press("Enter", 0)
	b.showing(env.Title)

	b.press("1", 0)
	b.press("Enter", 0)
	time.Sleep(700 * time.Millisecond)
	f.untouched(id)
	b.press("x", 0)
	time.Sleep(500 * time.Millisecond)
	if b.eval(confirmUp) == "true" {
		t.Fatal("a dismissal carrying the old note was offered")
	}

	// Clearing it is one click, and then the answer goes without it.
	b.mouseClick("#stale-clear", 1)
	time.Sleep(450 * time.Millisecond)
	b.press("Enter", 0)
	waitReply(t, f, id, `"choice":"one"`)
	if got := f.reply(id); strings.Contains(got, "all of them") {
		t.Fatalf("the old note was sent: %s", got)
	}
}

// N1: a plain Enter on a text question goes to the box, as the docs say.
func TestBrowserEnterOnATextQuestionGoesToTheBox(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", operator.Envelope{Type: "text", Title: "What name?"})
	b := openPage(t, f)
	b.showing("What name?")

	b.press("i", 0)
	b.typeText("akmac")
	b.press("Escape", 0)
	b.press("Enter", 0)
	time.Sleep(700 * time.Millisecond)
	f.untouched(id)
	if got := b.eval(`document.activeElement && document.activeElement.id`); got != "text" {
		t.Fatalf("Enter left the focus on %q, want the box", got)
	}
	b.press("Enter", 4)
	waitReply(t, f, id, `"text":"akmac"`)
}

// N2: a card that cannot be shown does not stop the page from showing or
// answering the ones behind it.
func TestBrowserAHugeCardDoesNotHideTheOthers(t *testing.T) {
	t.Parallel()
	for name, src := range map[string]string{
		"wide table": "Rotate the logs?\n\n" + strings.Repeat("a|", 4500) + "\n|-|\n" + strings.Repeat("|\n", 4500),
		"blank run":  "- a\n" + strings.Repeat("\n", 126000) + "  b\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			env := poll("Rotate the logs?")
			env.Urgency = "now"
			heavy := f.ask(f.snapshot("heavy", src, nil), env)
			paper := f.ask("", poll("Order paper?"))
			b := openPage(t, f)
			start := time.Now()
			b.waitFor("the first card", `!document.getElementById('stack').hidden && document.getElementById('title').textContent === 'Rotate the logs?'`)
			if took := time.Since(start); took > 8*time.Second {
				t.Fatalf("the heavy card took %v to appear", took)
			}
			time.Sleep(450 * time.Millisecond)
			b.press("j", 0)
			b.showing("Order paper?")
			b.press("2", 0)
			b.press("Enter", 0)
			waitReply(t, f, paper, `"choice":"two"`)
			f.untouched(heavy)
		})
	}
}

// N2: whatever goes wrong with one card's response, the queue stays usable.
func TestBrowserACardThatFailsToLoadDoesNotHideTheOthers(t *testing.T) {
	t.Parallel()
	for name, response := range map[string]string{
		"not JSON":        `new Response('{"card":', {status: 200})`,
		"server error":    `new Response('{}', {status: 500})`,
		"card error":      `new Response('{"error":"disk on fire"}', {status: 200})`,
		"dropped":         `Promise.reject(new TypeError('Failed to fetch'))`,
		"no answer":       `new Promise((_, no) => init.signal && init.signal.addEventListener('abort', () => no(init.signal.reason)))`,
		"cannot be drawn": `new Response(JSON.stringify({card: {id: 'BAD', options: null}}), {status: 200})`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			env := poll("Rotate the logs?")
			env.Urgency = "now"
			bad := f.ask("", env)
			paper := f.ask("", poll("Order paper?"))
			b := startBrowser(t)
			quoted, _ := json.Marshal(bad)
			b.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": `(() => {
  const real = window.fetch.bind(window), timeout = AbortSignal.timeout.bind(AbortSignal);
  AbortSignal.timeout = () => timeout(500);
  window.fetch = (path, init) => String(path) === '/api/card?id=' + encodeURIComponent(` + string(quoted) + `)
    ? Promise.resolve().then(() => ` + strings.ReplaceAll(response, "'BAD'", string(quoted)) + `)
    : real(path, init);
})()`}, nil)
			serve(t, f, b)
			b.showing("Rotate the logs?")
			b.says("This card could not be shown here.")
			b.press("j", 0)
			b.showing("Order paper?")
			b.press("2", 0)
			b.press("Enter", 0)
			waitReply(t, f, paper, `"choice":"two"`)
			f.untouched(bad)
		})
	}
}

// N3. The reviewer's reproduction, with real mouse events: the second click of
// a double click on Send lands on an option of the next card.
func TestBrowserDoubleClickDoesNotPickOnTheNextCard(t *testing.T) {
	f := newFixture(t)
	day := poll("Which day?")
	day.Urgency = "now"
	first := f.ask("", day)
	many := operator.Envelope{Type: "multi", Title: "Which exports should I delete?"}
	for _, month := range []string{"january", "february", "march", "april", "may", "june", "july"} {
		many.Options = append(many.Options, operator.Option{Key: month, Label: month})
	}
	second := f.ask("", many)
	b := openPage(t, f)
	b.showing("Which day?")

	b.press("1", 0)
	x, y := b.centerOf("#send")
	b.mouse("mousePressed", x, y, 1)
	b.mouse("mouseReleased", x, y, 1)
	waitReply(t, f, first, `"choice":"one"`)
	b.waitFor("the next card", titled("Which exports should I delete?"))
	if got := b.eval(fmt.Sprintf(`!!document.elementFromPoint(%f, %f).closest('.option')`, x, y)); got != "true" {
		t.Fatal("no option is under the pointer; the test is not testing anything")
	}
	b.mouse("mousePressed", x, y, 2)
	b.mouse("mouseReleased", x, y, 2)
	b.stays("the second click picked an option on the next card", `document.querySelectorAll('.option.picked').length === 0`)

	b.press("1", 0)
	b.press("Enter", 0)
	waitReply(t, f, second, `"choices":["january"]`)
}

// N3. Input aimed at what was on screen before does not act on what replaced
// it, whichever control it reaches. Each case stretches the page's settling
// time so that "right after" does not depend on how fast Chrome is.
func TestBrowserInputAimedAtTheCardBefore(t *testing.T) {
	t.Parallel()
	const slow = `settle = 2500`
	// answered sets up a poll that the operator answers, with next behind it,
	// and returns once next has just been drawn.
	answered := func(t *testing.T, artifact func(*fixture) string, next operator.Envelope) (*fixture, *browser, string) {
		f := newFixture(t)
		day := poll("Which day?")
		day.Urgency = "now"
		first := f.ask("", day)
		path := ""
		if artifact != nil {
			path = artifact(f)
		}
		id := f.ask(path, next)
		b := openPage(t, f)
		b.showing("Which day?")
		b.press("1", 0)
		b.press("Enter", 0)
		b.eval(slow)
		waitReply(t, f, first, `"choice":"one"`)
		b.waitFor("the next card", titled(next.Title))
		return f, b, id
	}
	notice := operator.Envelope{Type: "ack", Title: "Disk is nearly full", Urgency: "low"}

	t.Run("Send", func(t *testing.T) {
		f, b, id := answered(t, nil, notice)
		b.mouseClick("#send", 1)
		time.Sleep(700 * time.Millisecond)
		f.untouched(id)
	})
	t.Run("Enter", func(t *testing.T) {
		f, b, id := answered(t, nil, notice)
		time.Sleep(600 * time.Millisecond)
		b.press("Enter", 0)
		time.Sleep(700 * time.Millisecond)
		f.untouched(id)
	})
	t.Run("an option", func(t *testing.T) {
		_, b, _ := answered(t, nil, poll("Order paper?"))
		b.mouseClick(".option", 1)
		b.stays("a click picked an option on a card that had just appeared", `document.querySelectorAll('.option.picked').length === 0`)
	})
	t.Run("a digit", func(t *testing.T) {
		_, b, _ := answered(t, nil, poll("Order paper?"))
		b.press("2", 0)
		b.stays("a digit picked an option on a card that had just appeared", `document.querySelectorAll('.option.picked').length === 0`)
	})
	t.Run("Add a note", func(t *testing.T) {
		_, b, _ := answered(t, nil, poll("Order paper?"))
		b.mouseClick("#note-button", 1)
		b.stays("a click opened a note on a card that had just appeared", `document.getElementById('note').hidden`)
	})
	t.Run("n", func(t *testing.T) {
		_, b, _ := answered(t, nil, poll("Order paper?"))
		b.press("n", 0)
		b.stays("n opened a note on a card that had just appeared", `document.getElementById('note').hidden`)
	})
	t.Run("i and the text box", func(t *testing.T) {
		_, b, _ := answered(t, nil, operator.Envelope{Type: "text", Title: "What name?"})
		b.press("i", 0)
		b.stays("i focused the box of a card that had just appeared", `document.activeElement.id !== 'text'`)
		b.mouseClick("#text", 1)
		b.stays("a click focused the box of a card that had just appeared", `document.activeElement.id !== 'text'`)
	})
	t.Run("Dismiss", func(t *testing.T) {
		_, b, _ := answered(t, nil, poll("Order paper?"))
		b.mouseClick("#dismiss", 1)
		b.stays("a click offered to dismiss a card that had just appeared", `document.getElementById('confirm').hidden`)
	})
	t.Run("x then y", func(t *testing.T) {
		f, b, id := answered(t, nil, poll("Order paper?"))
		b.press("x", 0)
		time.Sleep(300 * time.Millisecond)
		b.press("y", 0)
		time.Sleep(700 * time.Millisecond)
		f.untouched(id)
	})
	t.Run("typing that runs on", func(t *testing.T) {
		f, b, id := answered(t, nil, poll("Order paper?"))
		b.eval(`settle = 700`)
		// The rest of a word the operator was still typing when the card changed.
		for _, k := range strings.Split("thatisexactlyright", "") {
			b.press(k, 0)
			time.Sleep(120 * time.Millisecond)
		}
		time.Sleep(700 * time.Millisecond)
		f.untouched(id)
		if b.eval(confirmUp) == "true" {
			t.Fatal("running text opened a dismissal")
		}
	})
	t.Run("a details section", func(t *testing.T) {
		_, b, _ := answered(t, func(f *fixture) string {
			return f.snapshot("s1", "<details>\n<summary>More</summary>\n\nInside.\n</details>\n", nil)
		}, poll("Order paper?"))
		b.mouseClick("#body summary", 1)
		b.stays("a click opened a section of a card that had just appeared", `!document.querySelector('#body details').open`)
		b.press("o", 0)
		b.stays("o opened a section of a card that had just appeared", `!document.querySelector('#body details').open`)
	})
	t.Run("a link", func(t *testing.T) {
		_, b, _ := answered(t, func(f *fixture) string {
			return f.snapshot("s1", "[the run](https://ci.invalid/9)\n", nil)
		}, poll("Order paper?"))
		b.eval(`window.followed = 0; document.addEventListener('click', (e) => { if (e.target.closest('a')) { window.followed++; e.preventDefault(); } })`)
		b.mouseClick("#body a", 1)
		b.stays("a click followed a link on a card that had just appeared", `window.followed === 0`)
	})
	t.Run("a queue dot", func(t *testing.T) {
		f := newFixture(t)
		a := poll("Which day?")
		a.Urgency = "high"
		f.ask("", a)
		f.ask("", poll("Order paper?"))
		b := openPage(t, f)
		b.showing("Which day?")
		b.press("j", 0)
		b.showing("Order paper?")
		x, y := b.centerOf(".dot:nth-child(1)")
		b.eval(slow)
		urgent := poll("Is the building on fire?")
		urgent.Urgency = "now"
		f.ask("", urgent)
		b.waitFor("a third dot", `document.querySelectorAll('.dot').length === 3`)
		b.mouse("mousePressed", x, y, 1)
		b.mouse("mouseReleased", x, y, 1)
		b.stays("a click on a dot that had just moved opened another card", titled("Order paper?"))
	})
	t.Run("a press held across the change", func(t *testing.T) {
		f := newFixture(t)
		first := notice
		first.Title, first.Urgency = "Battery is low", "now"
		f.ask("", first)
		id := f.ask("", notice)
		b := openPage(t, f)
		b.showing("Battery is low")
		x, y := b.centerOf("#send")
		b.mouse("mousePressed", x, y, 1)
		b.press("j", 0)
		b.showing("Disk is nearly full")
		b.mouse("mouseReleased", x, y, 1)
		time.Sleep(700 * time.Millisecond)
		f.untouched(id)
	})
	t.Run("j", func(t *testing.T) {
		f, b, _ := answered(t, nil, poll("Order paper?"))
		f.ask("", poll("Buy a disk?"))
		b.waitFor("a second dot", `document.querySelectorAll('.dot').length === 2`)
		b.press("j", 0)
		b.stays("j skipped a card that had just appeared", titled("Order paper?"))
	})
	t.Run("y before the confirmation was seen", func(t *testing.T) {
		f := newFixture(t)
		id := f.ask("", approval())
		b := openPage(t, f)
		b.showing("Delete the old exports?")
		b.press("1", 0)
		b.press("Enter", 0)
		b.eval(slow)
		b.waitFor("the confirm", confirmUp)
		b.press("y", 0)
		time.Sleep(700 * time.Millisecond)
		f.untouched(id)
	})
	t.Run("Confirm before it was seen", func(t *testing.T) {
		f := newFixture(t)
		id := f.ask("", approval())
		b := openPage(t, f)
		b.showing("Delete the old exports?")
		b.press("1", 0)
		b.press("Enter", 0)
		b.eval(slow)
		b.waitFor("the confirm", confirmUp)
		b.mouseClick("#confirm-yes", 1)
		time.Sleep(700 * time.Millisecond)
		f.untouched(id)
	})
	t.Run("Enter as the banner appears", func(t *testing.T) {
		f := newFixture(t)
		env := poll("Ship on Friday?")
		id := f.ask("", env)
		b := openPage(t, f)
		b.showing("Ship on Friday?")
		b.eval(slow)
		env.Title = "Ship on Friday and delete the bucket?"
		f.revise(id, "", env)
		b.says("The agent changed this card while you were reading it.")
		b.press("Enter", 0)
		b.stays("Enter dismissed a banner that had just appeared", titled("Ship on Friday?"))
	})
}

// Safety: Enter acts on the control the operator has put the focus on. It does
// not send the pick while another option, or Dismiss, shows the focus ring.
func TestBrowserEnterActsOnTheFocusedControl(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", poll("Which day?"))
	b := openPage(t, f)
	b.showing("Which day?")

	b.press("1", 0)
	b.eval(`document.querySelectorAll('.option')[1].focus()`)
	b.press("Enter", 0)
	time.Sleep(700 * time.Millisecond)
	f.untouched(id)
	if got := b.eval(`[...document.querySelectorAll('.option.picked .label')].map(x => x.textContent).join()`); got != "Second" {
		t.Fatalf("Enter on the focused Second left %q picked", got)
	}

	b.eval(`document.getElementById('dismiss').focus()`)
	b.press("Enter", 0)
	b.confirms()
	f.untouched(id)
	b.press("Escape", 0)
	b.waitFor("the confirm to close", `document.getElementById('confirm').hidden`)
	settleDown()

	// The page rebuilds the options when another card arrives; the focus stays.
	b.eval(`document.querySelectorAll('.option')[0].focus()`)
	f.ask("", poll("Order paper?"))
	b.waitFor("the second dot", `document.querySelectorAll('.dot').length === 2`)
	b.press("Enter", 0)
	time.Sleep(700 * time.Millisecond)
	f.untouched(id)

	// With nothing focused, Enter sends the pick.
	b.press("Enter", 0)
	waitReply(t, f, id, `"choice":"one"`)
}

// N2, in a figure: nested <use> elements multiply, and a kilobyte of them is
// enough to hang the tab.
func TestBrowserAFigureCannotFreezeThePage(t *testing.T) {
	f := newFixture(t)
	env := poll("Rotate the logs?")
	env.Urgency = "now"
	heavy := f.ask(f.snapshot("s1", "![The plan](b.svg)\n", map[string]string{"b.svg": svgBomb()}), env)
	paper := f.ask("", poll("Order paper?"))
	b := openPage(t, f)
	b.showing("Rotate the logs?")
	b.waitFor("the figure to be named as not shown", `document.getElementById('body').textContent.includes('Figure unavailable: The plan')`)
	b.press("j", 0)
	b.showing("Order paper?")
	b.press("2", 0)
	b.press("Enter", 0)
	waitReply(t, f, paper, `"choice":"two"`)
	f.untouched(heavy)
}

// A notice has no note box, so it sends no note, even one typed while the ask
// was still a question.
func TestBrowserAHeldNoteDoesNotRideOnANotice(t *testing.T) {
	f := newFixture(t)
	card := f.snapshot("s1", "March is done.\n", nil)
	id := f.ask(card, poll("Delete the March exports?"))
	b := openPage(t, f)
	b.showing("Delete the March exports?")

	b.press("n", 0)
	b.typeText("yes, all of them")
	b.press("Escape", 0)
	f.revise(id, card, operator.Envelope{Type: "ack", Title: "I deleted the March exports"})
	b.says("The agent changed this card while you were reading it.")
	b.press("Enter", 0)
	b.showing("I deleted the March exports")
	f.write(card, "March and April are done.\n")
	b.says("The agent changed this card while you were reading it.")
	b.press("Enter", 0)
	b.says("without a revision, so it cannot be answered")
	b.eval(`(() => {
  const real = window.fetch.bind(window);
  window.fetch = (path, init) => {
    if (String(path) === '/api/dismiss') window.dismissal = JSON.parse(init.body);
    return real(path, init);
  };
})()`)
	// The words were typed for the question, so they are held on the notice too.
	b.press("x", 0)
	time.Sleep(500 * time.Millisecond)
	if got := b.eval(`!!window.dismissal`); got != "false" {
		t.Fatal("a held note was dismissed with, or dropped")
	}
	b.mouseClick("#stale-clear", 1)
	time.Sleep(450 * time.Millisecond)
	b.press("x", 0)
	b.waitFor("the dismissal to be sent", `!!window.dismissal`)
	if got := b.eval(`window.dismissal.note`); got != "" {
		t.Fatalf("a cleared note was sent: %q", got)
	}
}

// tabTo presses Tab until the focus is on the element expression names.
func (b *browser) tabTo(expression string) {
	b.t.Helper()
	for i := 0; i < 40; i++ {
		b.press("Tab", 0)
		if b.eval(`document.activeElement === (`+expression+`)`) == "true" {
			return
		}
	}
	b.t.Fatalf("Tab never reached %s", expression)
}

// revised opens a page on env, lets before type something, then has the agent
// revise the ask to title and reads the new version from the banner.
func revised(t *testing.T, env operator.Envelope, title string, before func(*browser)) (*fixture, *browser, string) {
	t.Helper()
	f := newFixture(t)
	id := f.ask("", env)
	b := openPage(t, f)
	b.showing(env.Title)
	before(b)
	b.press("Escape", 0)
	env.Title = title
	f.revise(id, "", env)
	b.says("The agent changed this card while you were reading it.")
	b.press("Enter", 0)
	b.showing(title)
	b.waitFor("Send to wait", `document.getElementById('send').disabled`)
	return f, b, id
}

// B1. Safety: held words are released by different words or by taking them back,
// and not by keys that leave them as they were.
func TestBrowserHeldWordsAreNotReleasedByKeysThatChangeNothing(t *testing.T) {
	t.Parallel()
	folder := func(t *testing.T) (*fixture, *browser, string) {
		return revised(t, operator.Envelope{Type: "text", Title: "Which folder should I delete?"},
			"Which folder should I keep? I will delete every other one.",
			func(b *browser) {
				b.press("i", 0)
				b.typeText("old-exports")
			})
	}
	refused := func(f *fixture, b *browser, id string) {
		t.Helper()
		b.press("Enter", 4)
		time.Sleep(700 * time.Millisecond)
		f.untouched(id)
		if b.eval(`document.getElementById('send').disabled && !document.getElementById('stale').hidden`) != "true" {
			t.Fatalf("the words are no longer held\npage says:\n%s", b.eval("document.body.innerText"))
		}
	}

	t.Run("a space and a backspace", func(t *testing.T) {
		f, b, id := folder(t)
		b.press("i", 0)
		b.press(" ", 0)
		b.press("Backspace", 0)
		if got := b.eval(`document.getElementById('text').value`); got != "old-exports" {
			t.Fatalf("the box holds %q", got)
		}
		refused(f, b, id)
	})
	t.Run("an Enter that adds a newline", func(t *testing.T) {
		f, b, id := folder(t)
		b.press("Enter", 0)
		b.press("Enter", 0)
		if got := b.eval(`JSON.stringify(document.getElementById('text').value)`); got != `"old-exports\n"` {
			t.Fatalf("the box holds %s", got)
		}
		refused(f, b, id)
	})
	t.Run("a letter typed and deleted", func(t *testing.T) {
		f, b, id := folder(t)
		b.press("i", 0)
		b.press("z", 0)
		b.press("Backspace", 0)
		refused(f, b, id)
	})
	t.Run("a note", func(t *testing.T) {
		f, b, id := revised(t, poll("Delete the test exports?"), "Delete ALL exports, production included?", func(b *browser) {
			b.press("n", 0)
			b.typeText("yes, all of them")
		})
		b.press("1", 0)
		b.press("n", 0)
		b.press(" ", 0)
		refused(f, b, id)
	})
	t.Run("different words are released", func(t *testing.T) {
		f, b, id := folder(t)
		b.press("i", 0)
		b.typeText("-keep")
		b.press("Enter", 4)
		waitReply(t, f, id, `"text":"old-exports-keep"`)
	})
}

// B2. Safety: after a digit, Enter sends what the digit picked, wherever the
// focus had been left.
func TestBrowserEnterAfterADigitSendsThatPick(t *testing.T) {
	t.Parallel()
	const first = `document.querySelectorAll('.option')[0]`
	dragOff := func(b *browser) {
		x, y := b.centerOf(".option")
		b.mouse("mousePressed", x, y, 1)
		b.mouse("mouseReleased", 5, 890, 1)
	}
	for name, before := range map[string]func(*browser){
		"Tab to First":               func(b *browser) { b.tabTo(first) },
		"a click on First cancelled": dragOff,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			id := f.ask("", poll("Which day?"))
			b := openPage(t, f)
			b.showing("Which day?")
			before(b)
			if b.eval(`document.querySelectorAll('.option.picked').length`) != "0" {
				t.Fatal("putting the focus on First picked it")
			}
			b.press("2", 0)
			b.press("Enter", 0)
			waitReply(t, f, id, `"choice":"two"`)
		})
	}
	t.Run("a click on First cancelled after the digit", func(t *testing.T) {
		f := newFixture(t)
		id := f.ask("", poll("Which day?"))
		b := openPage(t, f)
		b.showing("Which day?")
		b.press("2", 0)
		dragOff(b)
		b.press("Enter", 0)
		waitReply(t, f, id, `"choice":"two"`)
	})
	t.Run("a multi", func(t *testing.T) {
		f := newFixture(t)
		env := poll("Which pages?")
		env.Type = "multi"
		id := f.ask("", env)
		b := openPage(t, f)
		b.showing("Which pages?")
		b.tabTo(first)
		b.press("2", 0)
		b.press("Enter", 0)
		waitReply(t, f, id, `"choices":["two"]`)
	})
}

// B3. Safety: Enter aimed at a control that has gone does nothing.
func TestBrowserEnterOnAControlThatWentAway(t *testing.T) {
	t.Parallel()
	t.Run("a queue dot", func(t *testing.T) {
		f := newFixture(t)
		day := poll("Which day?")
		day.Urgency = "now"
		id := f.ask("", day)
		paper := f.ask("", poll("Order paper?"))
		b := openPage(t, f)
		b.showing("Which day?")
		b.waitFor("two dots", `document.querySelectorAll('.dot').length === 2`)
		settleDown()
		b.press("1", 0)
		b.tabTo(`document.querySelectorAll('.dot')[1]`)
		if _, err := f.svc.Withdraw(operator.WithdrawInput{From: "agent:a", AskID: paper}); err != nil {
			t.Fatal(err)
		}
		b.waitFor("the dot to go", `document.querySelectorAll('.dot').length === 1`)
		settleDown()
		b.press("Enter", 0)
		time.Sleep(700 * time.Millisecond)
		f.untouched(id)
		b.press("Enter", 0)
		time.Sleep(700 * time.Millisecond)
		f.untouched(id)
		if got := b.eval(`document.getElementById('toast').textContent`); !strings.Contains(got, "Press Esc") {
			t.Fatalf("the page does not say why Enter did nothing: %q", got)
		}
		b.press("Escape", 0)
		b.press("Enter", 0)
		waitReply(t, f, id, `"choice":"one"`)
	})
	t.Run("the banner's button", func(t *testing.T) {
		f := newFixture(t)
		id := f.ask("", poll("Which day?"))
		b := openPage(t, f)
		b.showing("Which day?")
		b.press("1", 0)
		b.eval(`window.realFetch = window.fetch; window.fetch = () => Promise.reject(new TypeError('down'))`)
		b.says("This page’s server is not running.")
		b.tabTo(`document.getElementById('banner-button')`)
		b.eval(`window.fetch = window.realFetch`)
		b.waitFor("the banner to go", `document.getElementById('banner').hidden`)
		settleDown()
		b.press("Enter", 0)
		time.Sleep(700 * time.Millisecond)
		f.untouched(id)
	})
}

// B4. Safety: nothing is cut. Over the service's limit, which is in bytes, the
// page says so and sends nothing.
func TestBrowserWordsOverTheLimit(t *testing.T) {
	t.Parallel()
	over := func(t *testing.T, f *fixture, b *browser, id, box, want string, words string) {
		t.Helper()
		var got string
		if err := json.Unmarshal([]byte(b.eval(`JSON.stringify(document.getElementById('`+box+`').value)`)), &got); err != nil {
			t.Fatal(err)
		}
		if got != words {
			t.Fatalf("the box holds %d bytes of the %d that were pasted", len(got), len(words))
		}
		if said := b.eval(`document.getElementById('hint').innerText`); !strings.Contains(said, want) {
			t.Fatalf("the page says %q, want %q", said, want)
		}
		b.press("Enter", 4)
		time.Sleep(700 * time.Millisecond)
		f.untouched(id)
		if b.eval(`document.getElementById('send').disabled`) != "true" {
			t.Fatal("Send is on for words over the limit")
		}
	}

	t.Run("a note", func(t *testing.T) {
		f := newFixture(t)
		id := f.ask("", poll("Clear the buckets?"))
		b := openPage(t, f)
		b.showing("Clear the buckets?")
		words := strings.Repeat("x", 1049) + " Do NOT touch the production bucket."
		b.press("1", 0)
		b.press("n", 0)
		b.typeText(words)
		over(t, f, b, id, "note", "Your note is 1,085 bytes and the limit is 1,024. Shorten it by 61 bytes to send or dismiss.", words)
		if b.eval(`document.getElementById('dismiss').disabled`) != "true" {
			t.Fatal("Dismiss is on for a note over the limit")
		}
	})
	t.Run("an answer", func(t *testing.T) {
		f := newFixture(t)
		id := f.ask("", operator.Envelope{Type: "text", Title: "What config?"})
		b := openPage(t, f)
		b.showing("What config?")
		words := strings.Repeat("x", 4200) + "\ndry_run: true"
		b.press("i", 0)
		b.typeText(words)
		over(t, f, b, id, "text", "Your answer is 4,214 bytes and the limit is 4,096. Shorten it by 118 bytes to send.", words)
		if b.eval(`document.getElementById('dismiss').disabled`) != "false" {
			t.Fatal("Dismiss is off for an answer it would not carry")
		}
	})
	t.Run("bytes, not characters", func(t *testing.T) {
		f := newFixture(t)
		id := f.ask("", operator.Envelope{Type: "text", Title: "What name?"})
		b := openPage(t, f)
		b.showing("What name?")
		words := strings.Repeat("é", 2049)
		b.press("i", 0)
		b.typeText(words)
		over(t, f, b, id, "text", "Your answer is 4,098 bytes and the limit is 4,096. Shorten it by 2 bytes to send.", words)
		b.press("Backspace", 0)
		b.press("Enter", 4)
		waitReply(t, f, id, strings.Repeat("é", 2048)+`"`)
	})
}

// Every state that turns Send or Dismiss off says why and how to get out of it.
func TestBrowserSaysWhySendIsOff(t *testing.T) {
	f := newFixture(t)
	day := poll("Which day?")
	day.Urgency = "now"
	f.ask("", day)
	f.ask("", operator.Envelope{Type: "text", Title: "What name?"})
	b := openPage(t, f)
	b.showing("Which day?")
	hint := func(want string) {
		t.Helper()
		if got := b.eval(`document.getElementById('hint').innerText`); !strings.Contains(got, want) {
			t.Fatalf("the page says %q, want %q", got, want)
		}
	}
	hint("Pick an option or add a note to send.")
	b.press("1", 0)
	if got := b.eval(`document.getElementById('hint').innerText`); got != "" {
		t.Fatalf("with Send on, the page still says %q", got)
	}
	b.hold()
	b.press("Enter", 0)
	b.waitHeld()
	hint("Sending…")
	b.release()
	b.showing("What name?")
	hint("Type your answer to send it.")
}

// P3. A note does not take Dismiss away from a card that cannot be answered
// without saying so.
func TestBrowserANoteOnACardThatCannotBeAnswered(t *testing.T) {
	f := newFixture(t)
	card := f.snapshot("s1", "Ship on Friday\n", nil)
	id := f.ask(card, poll("Ship?"))
	b := openPage(t, f)
	b.showing("Ship?")
	b.press("n", 0)
	b.typeText("after lunch")
	b.press("Escape", 0)
	f.write(card, "Ship on Friday AND delete the old bucket\n")
	b.says("The agent changed this card while you were reading it.")
	b.press("Enter", 0)
	b.says("without a revision, so it cannot be answered")
	b.waitFor("the held note and its way out to be on screen", `document.getElementById('stale-clear').checkVisibility()`)
	b.mouseClick("#stale-clear", 1)
	time.Sleep(450 * time.Millisecond)
	b.press("x", 0)
	b.confirms()
	b.press("y", 0)
	waitReply(t, f, id, `"dismissed":true`)
}

// P3. The end of a long command is on screen without scrolling sideways.
func TestBrowserALongCommandWraps(t *testing.T) {
	f := newFixture(t)
	src := "```sh\nakagent cleanup --task rotate-the-logs-akmac-20261216 --host akmac --state-root /Users/someone/.local/state/akagent --force --also-delete-remote-branches\n```\n"
	f.ask(f.snapshot("s1", src, nil), poll("Run this?"))
	b := openPage(t, f)
	b.showing("Run this?")
	if got := b.eval(`(() => { const p = document.querySelector('#body pre'); return p.scrollWidth - p.clientWidth; })()`); got != "0" {
		t.Fatalf("%s px of the command are off to the right", got)
	}
}

// B3, the other way round: a click somewhere else is the operator moving on, so
// Enter is for the card again.
func TestBrowserEnterSendsAgainAfterAClick(t *testing.T) {
	f := newFixture(t)
	day := poll("Which day?")
	day.Urgency = "now"
	id := f.ask("", day)
	paper := f.ask("", poll("Order paper?"))
	b := openPage(t, f)
	b.showing("Which day?")
	b.waitFor("two dots", `document.querySelectorAll('.dot').length === 2`)
	settleDown()
	b.press("1", 0)
	b.tabTo(`document.querySelectorAll('.dot')[1]`)
	if _, err := f.svc.Withdraw(operator.WithdrawInput{From: "agent:a", AskID: paper}); err != nil {
		t.Fatal(err)
	}
	b.waitFor("the dot to go", `document.querySelectorAll('.dot').length === 1`)
	settleDown()
	b.mouseClick("#title", 1)
	b.press("Enter", 0)
	waitReply(t, f, id, `"choice":"one"`)
}

// Ordinary use with the mouse alone.
func TestBrowserAnswersWithTheMouse(t *testing.T) {
	f := newFixture(t)
	day := poll("Which day?")
	day.Urgency = "now"
	first := f.ask("", day)
	careful := approval()
	careful.Urgency = "high"
	second := f.ask("", careful)
	third := f.ask("", operator.Envelope{Type: "text", Title: "What name?"})
	last := poll("Order paper?")
	last.Urgency = "low"
	fourth := f.ask("", last)

	b := openPage(t, f)
	click := func(selector string) {
		t.Helper()
		b.mouseClick(selector, 1)
		time.Sleep(450 * time.Millisecond)
	}
	b.showing("Delete the old exports?")
	click(".option:nth-child(1)")
	click("#send")
	b.confirms()
	click("#confirm-no")
	f.untouched(second)
	click("#send")
	b.confirms()
	click("#confirm-yes")
	waitReply(t, f, second, `"choice":"one"`)

	b.showing("Which day?")
	click("#note-button")
	b.typeText("after lunch")
	// From inside the note: an option takes the keys back from the box.
	click(".option:nth-child(2)")
	if got := b.eval(`document.activeElement === document.body`); got != "true" {
		t.Fatal("a click on an option left the focus somewhere")
	}
	click("#send")
	waitReply(t, f, first, `"choice":"two","note":"after lunch"`)

	b.showing("What name?")
	click("#text")
	b.typeText("akmac")
	click("#send")
	waitReply(t, f, third, `"text":"akmac"`)

	b.showing("Order paper?")
	click("#dismiss")
	b.confirms()
	click("#confirm-yes")
	waitReply(t, f, fourth, `"dismissed":true`)
	b.waitFor("the empty page", `!document.getElementById('empty').hidden`)
}

// A card with a section to open and enough text to scroll.
func longCardWithASection(f *fixture) string {
	src := "<details>\n<summary>Why</summary>\n\nBecause.\n\n</details>\n\n" + strings.Repeat("Another line of the card to read.\n\n", 200)
	return f.snapshot("s1", src, nil)
}

const sectionOpen = `document.querySelector('#body details').open`

// Safety: reading on with a scroll key is not moving on from the control the
// operator tabbed to, so Enter is still for that control and sends nothing.
func TestBrowserScrollKeysKeepTheFocusedControl(t *testing.T) {
	t.Parallel()
	scrolls := []string{"ArrowDown", "PageDown", "End", "ArrowUp", "PageUp", "Home"}
	for _, key := range scrolls {
		t.Run("Dismiss, then "+key, func(t *testing.T) {
			f := newFixture(t)
			id := f.ask(longCardWithASection(f), poll("Which day?"))
			b := openPage(t, f)
			b.showing("Which day?")
			b.press("1", 0)
			b.tabTo(`document.getElementById('dismiss')`)
			b.press(key, 0)
			if got := b.eval(`document.activeElement === document.getElementById('dismiss')`); got != "true" {
				t.Fatalf("%s took the focus off Dismiss", key)
			}
			b.press("Enter", 0)
			b.confirms()
			f.untouched(id)
		})
	}
	t.Run("a section, opened and closed around reading it", func(t *testing.T) {
		f := newFixture(t)
		id := f.ask(longCardWithASection(f), poll("Which day?"))
		b := openPage(t, f)
		b.showing("Which day?")
		b.press("1", 0)
		b.tabTo(`document.querySelector('#body summary')`)
		b.press("Enter", 0)
		b.waitFor("the section to open", sectionOpen)
		b.press("ArrowDown", 0)
		b.waitFor("the page to scroll", `window.scrollY > 0`)
		b.press("Enter", 0)
		b.waitFor("the section to close", `!`+sectionOpen)
		time.Sleep(700 * time.Millisecond)
		f.untouched(id)
	})
	t.Run("another card's dot", func(t *testing.T) {
		f := newFixture(t)
		day := poll("Which day?")
		day.Urgency = "now"
		id := f.ask(longCardWithASection(f), day)
		f.ask("", poll("Order paper?"))
		b := openPage(t, f)
		b.showing("Which day?")
		b.waitFor("two dots", `document.querySelectorAll('.dot').length === 2`)
		settleDown()
		b.press("1", 0)
		b.tabTo(`document.querySelectorAll('.dot')[1]`)
		b.press("ArrowDown", 0)
		b.press("Enter", 0)
		b.showing("Order paper?")
		f.untouched(id)
	})
	t.Run("a letter still moves on", func(t *testing.T) {
		f := newFixture(t)
		id := f.ask(longCardWithASection(f), poll("Which day?"))
		b := openPage(t, f)
		b.showing("Which day?")
		b.press("1", 0)
		b.tabTo(`document.getElementById('dismiss')`)
		b.press("ArrowDown", 0)
		b.press("2", 0)
		b.press("Enter", 0)
		waitReply(t, f, id, `"choice":"two"`)
	})
}

// A section opened or closed with the mouse is reading, so Enter sends the pick
// as it does after any other click on the card.
func TestBrowserEnterSendsAfterASectionIsOpenedWithTheMouse(t *testing.T) {
	t.Parallel()
	t.Run("opened", func(t *testing.T) {
		f := newFixture(t)
		id := f.ask(longCardWithASection(f), poll("Which day?"))
		b := openPage(t, f)
		b.showing("Which day?")
		b.press("1", 0)
		b.mouseClick("#body summary", 1)
		b.waitFor("the section to open", sectionOpen)
		b.press("Enter", 0)
		waitReply(t, f, id, `"choice":"one"`)
	})
	t.Run("opened and closed", func(t *testing.T) {
		f := newFixture(t)
		id := f.ask(longCardWithASection(f), poll("Which day?"))
		b := openPage(t, f)
		b.showing("Which day?")
		b.press("1", 0)
		b.mouseClick("#body summary", 1)
		b.waitFor("the section to open", sectionOpen)
		time.Sleep(700 * time.Millisecond)
		b.mouseClick("#body summary", 1)
		b.waitFor("the section to close", `!`+sectionOpen)
		b.press("Enter", 0)
		waitReply(t, f, id, `"choice":"one"`)
	})
	t.Run("after tabbing to Dismiss", func(t *testing.T) {
		f := newFixture(t)
		id := f.ask(longCardWithASection(f), poll("Which day?"))
		b := openPage(t, f)
		b.showing("Which day?")
		b.press("1", 0)
		b.tabTo(`document.getElementById('dismiss')`)
		b.mouseClick("#body summary", 1)
		b.waitFor("the section to open", sectionOpen)
		b.press("Enter", 0)
		waitReply(t, f, id, `"choice":"one"`)
	})
}

// A notification's click names a card. The page opens on it, ahead of the cards
// that rank before it, whether or not it is among the cards the page lists.
func TestBrowserOpensOnTheNamedCard(t *testing.T) {
	t.Parallel()
	t.Run("a card behind another", func(t *testing.T) {
		f := newFixture(t)
		day := poll("Which day?")
		day.Urgency = "now"
		f.ask("", day)
		paper := f.ask("", poll("Order paper?"))
		f.srv.cfg.Card = paper
		b := openPage(t, f)
		b.showing("Order paper?")
		b.waitFor("the address to lose its fragment", `location.hash === ''`)
		b.press("2", 0)
		b.press("Enter", 0)
		waitReply(t, f, paper, `"choice":"two"`)
	})
	t.Run("a card newer than the 100 that are listed", func(t *testing.T) {
		f := newFixture(t)
		for i := 0; i < operator.MaxVisible; i++ {
			// One sender may have only a few asks open.
			f.advance(time.Second)
			note := operator.AskInput{From: fmt.Sprintf("agent:n%d", i/5), Envelope: operator.Envelope{Type: "ack", Title: fmt.Sprintf("Note %d", i)}}
			if _, err := f.svc.Ask(note); err != nil {
				t.Fatal(err)
			}
		}
		paper := f.ask("", poll("Order paper?"))
		list, err := f.svc.List()
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range list.Items {
			if it.ID == paper {
				t.Fatal("the card is listed, so this shows nothing")
			}
		}
		f.srv.cfg.Card = paper
		b := openPage(t, f)
		b.showing("Order paper?")
		b.press("2", 0)
		b.press("Enter", 0)
		waitReply(t, f, paper, `"choice":"two"`)
	})
}

// askToDelete stores a blocking yes-or-no ask. Such asks look alike, which is
// what makes answering the wrong one easy.
func (f *fixture) askToDelete(from, branch string, edit func(*operator.Envelope)) string {
	f.t.Helper()
	f.advance(time.Second)
	env := operator.Envelope{Type: "poll", Title: "Delete branch " + branch + "?", Blocking: true,
		Options: []operator.Option{{Key: "y", Label: "yes"}, {Key: "n", Label: "no"}}}
	if edit != nil {
		edit(&env)
	}
	res, err := f.svc.Ask(operator.AskInput{From: from, Envelope: env})
	if err != nil {
		f.t.Fatal(err)
	}
	return res.ID
}

// untouchedFrom is untouched for an ask that from sent.
func (f *fixture) untouchedFrom(from, id string) {
	f.t.Helper()
	for _, prefix := range []string{"ans-", "dis-"} {
		if m, err := f.svc.Store.ReadMessage(from, prefix+id); err == nil {
			f.t.Fatalf("%s was sent an answer meant for another card: %s", from, m.Text)
		}
	}
	m, err := f.svc.Store.ReadMessage(f.svc.Address, id)
	if err != nil {
		f.t.Fatal(err)
	}
	if m.AckedAt != nil {
		f.t.Fatalf("the ask from %s was closed", from)
	}
}

const (
	// pageArrived is a page that has drawn what it opens on, whatever that is.
	pageArrived = `!document.getElementById('stack').hidden || !document.getElementById('banner').hidden`
	clickedGone = "The card you clicked is no longer waiting."
)

// Safety: a notification stays up after its card has closed. A click on it
// opens the page on no card at all, so the keys and clicks meant for that card
// answer nothing, and moving on to another card is a step of its own.
func TestBrowserNotificationClickOnAClosedCard(t *testing.T) {
	t.Parallel()
	closings := []struct {
		name  string
		close func(t *testing.T, f *fixture) string // returns the id the click names
	}{
		{"withdrawn", func(t *testing.T, f *fixture) string {
			id := f.askToDelete("agent:one", "release-1", nil)
			if _, err := f.svc.Withdraw(operator.WithdrawInput{From: "agent:one", AskID: id}); err != nil {
				t.Fatal(err)
			}
			return id
		}},
		{"answered", func(t *testing.T, f *fixture) string {
			id := f.askToDelete("agent:one", "release-1", nil)
			if _, err := f.svc.Answer(operator.AnswerInput{ID: id, Choice: "n"}); err != nil {
				t.Fatal(err)
			}
			return id
		}},
		{"expired with the notification still up", func(t *testing.T, f *fixture) string {
			id := f.askToDelete("agent:one", "release-1", func(e *operator.Envelope) {
				e.Expires = f.svc.Now().Add(time.Minute).Format(time.RFC3339)
			})
			f.advance(2 * time.Minute)
			// Nothing has read the inbox since, which is why it is still up.
			if m, err := f.svc.Store.ReadMessage(f.svc.Address, id); err != nil || m.AckedAt != nil {
				t.Fatalf("the ask should be expired and not yet closed: %v", err)
			}
			return id
		}},
		{"an id that never existed", func(t *testing.T, f *fixture) string {
			return "ask-agent-one-never"
		}},
	}
	for _, closing := range closings {
		setup := func(t *testing.T) (f *fixture, other string) {
			f = newFixture(t)
			clicked := closing.close(t, f)
			other = f.askToDelete("agent:two", "release-2", nil)
			f.srv.cfg.Card = clicked
			return f, other
		}
		t.Run(closing.name+", then 1 and Enter", func(t *testing.T) {
			f, other := setup(t)
			b := openPage(t, f)
			b.waitFor("the page to arrive", pageArrived)
			settleDown()
			said, title := b.eval(banner), b.eval(`document.getElementById('stack').hidden ? '' : document.getElementById('title').textContent`)
			b.press("1", 0)
			b.press("Enter", 0)
			time.Sleep(1200 * time.Millisecond)
			f.untouchedFrom("agent:two", other)
			if !strings.Contains(said, clickedGone) || title != "" {
				t.Fatalf("the page opened on %q, saying %q", title, said)
			}
			// That Enter was for the banner. The other card is now up, with nothing
			// picked, and is answered as any card is.
			b.showing("Delete branch release-2?")
			if got := b.eval(`document.querySelectorAll('.option.picked').length`); got != "0" {
				t.Fatalf("the other card arrived with %s options picked", got)
			}
			b.press("Enter", 0)
			time.Sleep(700 * time.Millisecond)
			f.untouchedFrom("agent:two", other)
		})
		t.Run(closing.name+", then the mouse", func(t *testing.T) {
			// Where the first option and Send are when the other card is up: that
			// is where a hand that expects the clicked card goes.
			ref := newFixture(t)
			ref.askToDelete("agent:two", "release-2", nil)
			b := openPage(t, ref)
			b.showing("Delete branch release-2?")
			optionX, optionY := b.centerOf(".option:nth-child(1)")
			sendX, sendY := b.centerOf("#send")

			f, other := setup(t)
			serve(t, f, b)
			b.waitFor("the new page to arrive", `location.port === '`+f.srv.host[strings.LastIndex(f.srv.host, ":")+1:]+`' && (`+pageArrived+`)`)
			settleDown()
			said, title := b.eval(banner), b.eval(`document.getElementById('stack').hidden ? '' : document.getElementById('title').textContent`)
			for _, at := range [][2]float64{{optionX, optionY}, {sendX, sendY}} {
				b.mouse("mousePressed", at[0], at[1], 1)
				b.mouse("mouseReleased", at[0], at[1], 1)
				time.Sleep(600 * time.Millisecond)
			}
			time.Sleep(600 * time.Millisecond)
			f.untouchedFrom("agent:two", other)
			if !strings.Contains(said, clickedGone) || title != "" {
				t.Fatalf("the page opened on %q, saying %q", title, said)
			}
			b.says(clickedGone)
			b.mouseClick("#banner-button", 1)
			b.showing("Delete branch release-2?")
			f.untouchedFrom("agent:two", other)
		})
	}

	t.Run("nothing else was waiting, then a card arrives", func(t *testing.T) {
		f := newFixture(t)
		clicked := f.askToDelete("agent:one", "release-1", nil)
		if _, err := f.svc.Withdraw(operator.WithdrawInput{From: "agent:one", AskID: clicked}); err != nil {
			t.Fatal(err)
		}
		f.srv.cfg.Card = clicked
		b := openPage(t, f)
		b.waitFor("the page to say so", `document.body.innerText.includes('no longer waiting')`)
		other := f.askToDelete("agent:two", "release-2", nil)
		b.waitFor("the page to have listed the new card", `document.title === '(1) Cards'`)
		settleDown()
		said := b.eval(banner)
		b.press("1", 0)
		b.press("Enter", 0)
		time.Sleep(1200 * time.Millisecond)
		f.untouchedFrom("agent:two", other)
		if !strings.Contains(said, clickedGone) {
			t.Fatalf("the page says %q", said)
		}
		b.showing("Delete branch release-2?")
	})

	t.Run("nothing else is waiting", func(t *testing.T) {
		f := newFixture(t)
		f.srv.cfg.Card = "ask-agent-one-never"
		b := openPage(t, f)
		b.says(clickedGone)
		b.press("Enter", 0)
		b.waitFor("the empty page", `!document.getElementById('empty').hidden && document.getElementById('banner').hidden`)
	})

	t.Run("the page is reloaded", func(t *testing.T) {
		f, other := func() (*fixture, string) {
			f := newFixture(t)
			other := f.askToDelete("agent:two", "release-2", nil)
			f.srv.cfg.Card = "ask-agent-one-never"
			return f, other
		}()
		b := openPage(t, f)
		b.says(clickedGone)
		b.eval(`window.beforeReload = true`)
		b.call("Page.reload", nil, nil)
		b.waitFor("the reloaded page to arrive", `!window.beforeReload && (`+pageArrived+`)`)
		settleDown()
		b.press("1", 0)
		b.press("Enter", 0)
		time.Sleep(1200 * time.Millisecond)
		f.untouchedFrom("agent:two", other)
		b.showing("Delete branch release-2?")
	})
}

func TestBrowserSendsANoteAlone(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", approval())
	b := openPage(t, f)
	b.showing("Delete the old exports?")

	b.press("1", 0)
	b.press("1", 0) // a second press takes the pick back
	b.press("n", 0)
	b.typeText("ask me tomorrow")
	b.press("Enter", 4)
	b.confirms()
	if got := b.eval(`document.getElementById('confirm-text').textContent`); got != "No option picked · with your note: “ask me tomorrow”" {
		t.Fatalf("the confirmation says %q", got)
	}
	b.eval(`document.activeElement && document.activeElement.blur()`)
	b.press("y", 0)
	waitReply(t, f, id, `"note":"ask me tomorrow","no_choice":true`)
}

func TestBrowserSendsANoteOnANoticeAndOnATextQuestion(t *testing.T) {
	f := newFixture(t)
	first := operator.Envelope{Type: "ack", Title: "Battery is low", Urgency: "now"}
	note := f.ask("", first)
	name := f.ask("", operator.Envelope{Type: "text", Title: "What name?"})
	b := openPage(t, f)
	b.showing("Battery is low")
	button := func(want string) {
		t.Helper()
		if got := b.eval(`document.getElementById('send').firstChild.textContent`); got != want {
			t.Fatalf("the button says %q, want %q", got, want)
		}
	}
	button("Got it")
	b.press("n", 0)
	b.typeText("charge it tonight")
	button("Send note")
	b.press("Enter", 4)
	waitReply(t, f, note, `"note":"charge it tonight","no_choice":true`)

	b.showing("What name?")
	b.press("n", 0)
	b.typeText("ask me later")
	b.press("Enter", 4)
	waitReply(t, f, name, `"note":"ask me later","no_choice":true`)
	if got := f.reply(name); strings.Contains(got, `"text"`) {
		t.Fatalf("a note alone carried a typed answer: %s", got)
	}
}
