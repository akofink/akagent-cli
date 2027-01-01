package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
	"github.com/akofink/akagent-cli/internal/store"
)

// fixture is a server over a temporary store and state root. Nothing here can
// reach the real operator inbox.
type fixture struct {
	t    *testing.T
	root string
	svc  *operator.Service
	srv  *Server

	mu  sync.Mutex
	now time.Time
	sw  operator.SwitchState
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	root := filepath.Join(t.TempDir(), "akagent")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	s, err := store.OpenAt(root)
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{t: t, root: root, now: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC), sw: operator.SwitchState{Enabled: true}}
	f.svc = &operator.Service{Store: s, Address: "operator:test", Now: func() time.Time {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.now
	}}
	srv, err := New(Config{
		Open: func() (*operator.Service, error) { return f.svc, nil },
		Switch: func() operator.SwitchState {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.sw
		},
		StateRoot: root,
		Idle:      time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	f.srv = srv
	return f
}

func (f *fixture) advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

// snapshot writes a card and its figures into a new snapshot folder.
func (f *fixture) snapshot(name, card string, figures map[string]string) string {
	f.t.Helper()
	dir := filepath.Join(f.root, "card-snapshots", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		f.t.Fatal(err)
	}
	f.write(filepath.Join(dir, "card.md"), card)
	for file, body := range figures {
		f.write(filepath.Join(dir, file), body)
	}
	return filepath.Join(dir, "card.md")
}

func (f *fixture) write(path, body string) {
	f.t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) ask(artifact string, env operator.Envelope) string {
	f.t.Helper()
	f.advance(time.Second)
	res, err := f.svc.Ask(operator.AskInput{From: "agent:a", Artifact: artifact, Envelope: env})
	if err != nil {
		f.t.Fatal(err)
	}
	return res.ID
}

func (f *fixture) revise(id, artifact string, env operator.Envelope) {
	f.t.Helper()
	if _, err := f.svc.Ask(operator.AskInput{From: "agent:a", Revise: id, Artifact: artifact, Envelope: env}); err != nil {
		f.t.Fatal(err)
	}
}

func poll(title string) operator.Envelope {
	return operator.Envelope{Type: "poll", Title: title, Options: []operator.Option{{Key: "one", Label: "First"}, {Key: "two", Label: "Second"}}}
}

func approval() operator.Envelope {
	e := poll("Delete the old exports?")
	e.Kind, e.Blocking = "approval", true
	return e
}

// do sends a request to the handler as the page would, then lets edit change
// it first.
func (f *fixture) do(method, path string, body any, edit func(*http.Request)) *httptest.ResponseRecorder {
	f.t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			f.t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Host = f.srv.host
	req.Header.Set(keyHeader, f.srv.key)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if method == http.MethodPost {
		req.Header.Set("Origin", "http://"+f.srv.host)
		req.Header.Set("Content-Type", "application/json")
	}
	if edit != nil {
		edit(req)
	}
	rec := httptest.NewRecorder()
	f.srv.ServeHTTP(rec, req)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var out T
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *fixture) card(id string) cardView {
	f.t.Helper()
	res := decode[cardResponse](f.t, f.do("GET", "/api/card?id="+id, nil, nil))
	if res.Card == nil {
		f.t.Fatalf("no card for %s: %+v", id, res)
	}
	return *res.Card
}

func (f *fixture) state(shown string) stateView {
	f.t.Helper()
	return decode[stateView](f.t, f.do("GET", "/api/state?shown="+shown, nil, nil))
}

func (f *fixture) answer(c cardView, edit func(*request)) result {
	f.t.Helper()
	req := request{ID: c.ID, Revision: &c.Revision, Digest: c.Digest, Choice: "one"}
	if edit != nil {
		edit(&req)
	}
	return decode[result](f.t, f.do("POST", "/api/answer", req, nil))
}

func (f *fixture) dismiss(c cardView, edit func(*request)) result {
	f.t.Helper()
	req := request{ID: c.ID, Revision: &c.Revision}
	if edit != nil {
		edit(&req)
	}
	return decode[result](f.t, f.do("POST", "/api/dismiss", req, nil))
}

// reply returns the text of the answer or dismissal the asker received, or "".
func (f *fixture) reply(id string) string {
	f.t.Helper()
	for _, prefix := range []string{"ans-", "dis-"} {
		if m, err := f.svc.Store.ReadMessage("agent:a", prefix+id); err == nil {
			return m.Text
		}
	}
	return ""
}

func (f *fixture) untouched(id string) {
	f.t.Helper()
	if text := f.reply(id); text != "" {
		f.t.Fatalf("something was sent to the agent: %s", text)
	}
	m, err := f.svc.Store.ReadMessage(f.svc.Address, id)
	if err != nil {
		f.t.Fatal(err)
	}
	if m.AckedAt != nil {
		f.t.Fatal("the ask was closed")
	}
}

// Safety: another device cannot reach the page.

func TestListensOnLoopbackOnlyOnARandomPort(t *testing.T) {
	a, b := newFixture(t).srv, newFixture(t).srv
	for _, s := range []*Server{a, b} {
		addr := s.listener.Addr().(*net.TCPAddr)
		if !addr.IP.Equal(net.IPv4(127, 0, 0, 1)) || addr.Port == 0 {
			t.Fatalf("listening on %v, want 127.0.0.1 on an assigned port", addr)
		}
	}
	if a.host == b.host {
		t.Fatalf("two runs share the address %s", a.host)
	}
}

// Safety: a rebound host name is refused.

func TestHostMustBeExact(t *testing.T) {
	f := newFixture(t)
	port := strings.TrimPrefix(f.srv.host, "127.0.0.1:")
	for _, host := range []string{"", "localhost:" + port, "evil.example:" + port, "127.0.0.1", "127.0.0.1:1", "[::1]:" + port, "127.0.0.1:" + port + ".evil.example", "0.0.0.0:" + port} {
		for _, path := range []string{"/", "/api/state", "/api/card?id=x"} {
			rec := f.do("GET", path, nil, func(r *http.Request) { r.Host = host })
			if rec.Code != http.StatusForbidden {
				t.Errorf("Host %q on %s: status %d, want 403", host, path, rec.Code)
			}
		}
	}
	rec := f.do("GET", "http://evil.example/api/state", nil, nil)
	if rec.Code != http.StatusForbidden {
		t.Errorf("absolute-form URL for another host: status %d, want 403", rec.Code)
	}
}

// Safety: a web page the operator visits cannot read or answer.

func TestForeignOriginIsRefused(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", poll("go?"))
	c := f.card(id)
	port := strings.TrimPrefix(f.srv.host, "127.0.0.1:")
	for _, origin := range []string{"https://evil.example", "http://127.0.0.1:1", "http://localhost:" + port, "https://" + f.srv.host, "null", ""} {
		set := func(r *http.Request) { r.Header["Origin"] = []string{origin} }
		if rec := f.do("GET", "/api/state", nil, set); rec.Code != http.StatusForbidden {
			t.Errorf("GET with Origin %q: status %d, want 403", origin, rec.Code)
		}
		rec := f.do("POST", "/api/answer", request{ID: id, Revision: &c.Revision, Digest: c.Digest, Choice: "one"}, set)
		if rec.Code != http.StatusForbidden {
			t.Errorf("answer with Origin %q: status %d, want 403", origin, rec.Code)
		}
	}
	two := func(r *http.Request) { r.Header["Origin"] = []string{"http://" + f.srv.host, "https://evil.example"} }
	if rec := f.do("GET", "/api/state", nil, two); rec.Code != http.StatusForbidden {
		t.Errorf("two Origin headers: status %d, want 403", rec.Code)
	}
	f.untouched(id)
}

func TestPostWithoutOriginIsRefused(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", poll("go?"))
	c := f.card(id)
	for _, path := range []string{"/api/answer", "/api/dismiss", "/api/session"} {
		rec := f.do("POST", path, request{ID: id, Revision: &c.Revision, Digest: c.Digest, Choice: "one"}, func(r *http.Request) { r.Header.Del("Origin") })
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s without Origin: status %d, want 403", path, rec.Code)
		}
	}
	f.untouched(id)
}

func TestSecFetchSiteMustBeSameOrigin(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", poll("go?"))
	c := f.card(id)
	for _, site := range []string{"cross-site", "same-site", "none", ""} {
		set := func(r *http.Request) { r.Header["Sec-Fetch-Site"] = []string{site} }
		if rec := f.do("GET", "/api/card?id="+id, nil, set); rec.Code != http.StatusForbidden {
			t.Errorf("GET with Sec-Fetch-Site %q: status %d, want 403", site, rec.Code)
		}
		rec := f.do("POST", "/api/dismiss", request{ID: id, Revision: &c.Revision}, set)
		if rec.Code != http.StatusForbidden {
			t.Errorf("dismiss with Sec-Fetch-Site %q: status %d, want 403", site, rec.Code)
		}
	}
	f.untouched(id)
}

func TestPreflightIsRefusedWithoutCORSHeaders(t *testing.T) {
	f := newFixture(t)
	for _, path := range []string{"/", "/api/answer", "/api/state", "/api/session"} {
		rec := f.do("OPTIONS", path, nil, func(r *http.Request) {
			r.Header.Set("Origin", "https://evil.example")
			r.Header.Set("Access-Control-Request-Method", "POST")
			r.Header.Set("Access-Control-Request-Headers", keyHeader)
		})
		if rec.Code != http.StatusForbidden {
			t.Errorf("OPTIONS %s: status %d, want 403", path, rec.Code)
		}
		for name := range rec.Header() {
			if strings.HasPrefix(strings.ToLower(name), "access-control-") {
				t.Errorf("OPTIONS %s answered with %s", path, name)
			}
		}
	}
}

func TestOnlyJSONBodiesAreRead(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", poll("go?"))
	c := f.card(id)
	for _, media := range []string{"", "text/plain", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x"} {
		for _, path := range []string{"/api/answer", "/api/dismiss", "/api/session"} {
			rec := f.do("POST", path, request{ID: id, Revision: &c.Revision, Digest: c.Digest, Choice: "one"}, func(r *http.Request) { r.Header.Set("Content-Type", media) })
			if rec.Code != http.StatusUnsupportedMediaType {
				t.Errorf("%s as %q: status %d, want 415", path, media, rec.Code)
			}
		}
	}
	f.untouched(id)
}

func TestRequestBodyIsCapped(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", poll("go?"))
	c := f.card(id)
	rec := f.do("POST", "/api/answer", request{ID: id, Revision: &c.Revision, Digest: c.Digest, Choice: "one", Note: strings.Repeat("x", maxRequestBytes)}, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", rec.Code)
	}
	f.untouched(id)
}

func TestAnswerAndDismissNeedTheDrawnRevision(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", poll("go?"))
	for _, path := range []string{"/api/answer", "/api/dismiss"} {
		rec := f.do("POST", path, map[string]string{"id": id, "choice": "one"}, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s without a revision: status %d, want 400", path, rec.Code)
		}
	}
	f.untouched(id)
}

// Safety: the per-run secret.

func TestEveryAPICallNeedsTheKey(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", poll("go?"))
	c := f.card(id)
	req := request{ID: id, Revision: &c.Revision, Digest: c.Digest, Choice: "one"}
	for _, key := range []string{"", "wrong", f.srv.key + "x", f.srv.key[:len(f.srv.key)-1], f.srv.ticket} {
		set := func(r *http.Request) { r.Header.Set(keyHeader, key) }
		for _, call := range []struct {
			method, path string
			body         any
		}{{"GET", "/api/state", nil}, {"GET", "/api/card?id=" + id, nil}, {"POST", "/api/answer", req}, {"POST", "/api/dismiss", req}, {"GET", "/api/anything", nil}} {
			rec := f.do(call.method, call.path, call.body, set)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s with key %q: status %d, want 401", call.method, call.path, key, rec.Code)
			}
			if strings.Contains(rec.Body.String(), "go?") {
				t.Errorf("%s %s with key %q leaked a card", call.method, call.path, key)
			}
		}
	}
	f.untouched(id)
}

func TestKeyIsNotAcceptedInTheURL(t *testing.T) {
	f := newFixture(t)
	rec := f.do("GET", "/api/state?k="+f.srv.key+"&key="+f.srv.key, nil, func(r *http.Request) { r.Header.Del(keyHeader) })
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rec.Code)
	}
}

func TestTicketOpensOneSession(t *testing.T) {
	f := newFixture(t)
	_, ticket, ok := strings.Cut(f.srv.LaunchURL(), "#t=")
	if !ok || ticket == "" || ticket == f.srv.key {
		t.Fatalf("launch URL %q must carry a ticket that is not the key", f.srv.LaunchURL())
	}
	noKey := func(r *http.Request) { r.Header.Del(keyHeader) }
	for _, wrong := range []string{"", "nope", f.srv.key} {
		if rec := f.do("POST", "/api/session", map[string]string{"ticket": wrong}, noKey); rec.Code != http.StatusUnauthorized {
			t.Fatalf("ticket %q: status %d, want 401", wrong, rec.Code)
		}
	}
	got := decode[map[string]string](t, f.do("POST", "/api/session", map[string]string{"ticket": ticket}, noKey))
	if got["key"] != f.srv.key {
		t.Fatal("the ticket did not return the run's key")
	}
	for _, again := range []string{ticket, ""} {
		if rec := f.do("POST", "/api/session", map[string]string{"ticket": again}, noKey); rec.Code != http.StatusUnauthorized {
			t.Fatalf("a used ticket (%q) opened a second session: status %d", again, rec.Code)
		}
	}
}

func TestSecretStaysOutOfThePageAndItsAddress(t *testing.T) {
	f := newFixture(t)
	if u := f.srv.URL(); strings.Contains(u, f.srv.key) || strings.Contains(u, f.srv.ticket) || strings.Contains(u, "#") {
		t.Fatalf("URL() carries a secret: %s", u)
	}
	if u := f.srv.LaunchURL(); strings.Contains(u, f.srv.key) || !strings.Contains(u, "/#t=") {
		t.Fatalf("LaunchURL() must carry only a ticket, in the fragment: %s", u)
	}
	rec := f.do("GET", "/", nil, nil)
	all := rec.Body.String()
	for name, values := range rec.Header() {
		all += name + strings.Join(values, "")
	}
	if strings.Contains(all, f.srv.key) || strings.Contains(all, f.srv.ticket) || strings.Contains(all, string(f.srv.confirmKey)) {
		t.Fatal("the page or its headers carry a secret")
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q", got)
	}
}

// Safety: the content security policy.

func TestPageCSPAllowsOnlyItsOwnScript(t *testing.T) {
	f := newFixture(t)
	first, second := f.do("GET", "/", nil, nil), f.do("GET", "/", nil, nil)
	csp := first.Header().Get("Content-Security-Policy")
	_, rest, _ := strings.Cut(csp, "script-src 'nonce-")
	nonce, _, _ := strings.Cut(rest, "'")
	if len(nonce) < 16 {
		t.Fatalf("no nonce in %q", csp)
	}
	want := "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'; script-src 'nonce-" + nonce + "'; style-src 'nonce-" + nonce + "'; img-src data:; connect-src 'self'"
	if csp != want {
		t.Fatalf("CSP = %q\nwant  %q", csp, want)
	}
	if csp == second.Header().Get("Content-Security-Policy") {
		t.Fatal("the nonce was reused between two loads")
	}
	body := first.Body.String()
	if strings.Count(body, "<script") != 1 || !strings.Contains(body, `<script nonce="`+nonce+`">`) || strings.Contains(body, noncePlaceholder) {
		t.Fatal("the page's one script must carry the nonce")
	}
	for _, rec := range []*httptest.ResponseRecorder{first, f.do("GET", "/api/state", nil, nil), f.do("GET", "/nope", nil, nil)} {
		h := rec.Header()
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" || h.Get("Cross-Origin-Resource-Policy") != "same-origin" || !strings.HasPrefix(h.Get("Content-Security-Policy"), lockedCSP) {
			t.Fatalf("missing security headers: %v", h)
		}
	}
}

func TestOnlyKnownRoutesAreServed(t *testing.T) {
	f := newFixture(t)
	for _, path := range []string{"/nope", "/card-snapshots/", "/api/", "/api/file?path=/etc/hosts", "/../etc/hosts"} {
		if rec := f.do("GET", path, nil, nil); rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", path, rec.Code)
		}
	}
	if rec := f.do("POST", "/", nil, nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /: status %d, want 405", rec.Code)
	}
}

// Safety: a blocking approval needs its confirm, enforced here.

func TestServerRefusesAnUnconfirmedApproval(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", approval())
	c := f.card(id)
	first := f.answer(c, nil)
	if first.OK || first.Why != whyConfirm || first.Confirm == "" {
		t.Fatalf("an approval with no confirm: %+v", first)
	}
	f.untouched(id)
	if again := f.answer(c, nil); again.OK || again.Why != whyConfirm {
		t.Fatalf("a repeated unconfirmed approval: %+v", again)
	}
	for name, edit := range map[string]func(*request){
		"made-up token":  func(r *request) { r.Confirm = "true" },
		"other choice":   func(r *request) { r.Confirm, r.Choice = first.Confirm, "two" },
		"added note":     func(r *request) { r.Confirm, r.Note = first.Confirm, "and also this" },
		"dismiss action": func(r *request) { r.Confirm = f.srv.confirmToken("dismiss", *r) },
	} {
		if got := f.answer(c, edit); got.OK || got.Why != whyConfirm {
			t.Fatalf("%s: %+v", name, got)
		}
		f.untouched(id)
	}
	if got := f.answer(c, func(r *request) { r.Confirm = first.Confirm }); !got.OK {
		t.Fatalf("the confirmed approval: %+v", got)
	}
	if text := f.reply(id); !strings.Contains(text, `"choice":"one"`) {
		t.Fatalf("reply = %q", text)
	}
}

func TestConfirmDoesNotSurviveARevision(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", approval())
	c := f.card(id)
	token := f.answer(c, nil).Confirm
	changed := approval()
	changed.Title = "Delete the old exports and the originals?"
	f.revise(id, "", changed)
	if got := f.answer(c, func(r *request) { r.Confirm = token }); got.OK || got.Why != whyChanged {
		t.Fatalf("confirm after a revision: %+v", got)
	}
	f.untouched(id)
}

func TestOnlyBlockingApprovalsNeedConfirm(t *testing.T) {
	f := newFixture(t)
	calm := approval()
	calm.Blocking = false
	blockingDecision := poll("which?")
	blockingDecision.Blocking = true
	for _, env := range []operator.Envelope{calm, blockingDecision} {
		if got := f.answer(f.card(f.ask("", env)), nil); !got.OK {
			t.Fatalf("%+v: %+v", env, got)
		}
	}
}

func TestDismissingABlockingAskNeedsConfirm(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", approval())
	c := f.card(id)
	first := f.dismiss(c, nil)
	if first.OK || first.Why != whyConfirm {
		t.Fatalf("unconfirmed dismiss: %+v", first)
	}
	f.untouched(id)
	if got := f.dismiss(c, func(r *request) { r.Confirm = first.Confirm }); !got.OK {
		t.Fatalf("confirmed dismiss: %+v", got)
	}
	if text := f.reply(id); !strings.Contains(text, `"dismissed":true`) {
		t.Fatalf("reply = %q", text)
	}
}

// Safety: nobody answers text they did not read.

func TestChangedCardIsRefused(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", poll("Ship on Friday?"))
	c := f.card(id)
	f.revise(id, "", poll("Ship on Friday and delete the bucket?"))
	if got := f.answer(c, nil); got.OK || got.Why != whyChanged {
		t.Fatalf("answer to the old revision: %+v", got)
	}
	if got := f.dismiss(c, nil); got.OK || got.Why != whyChanged {
		t.Fatalf("dismiss of the old revision: %+v", got)
	}
	f.untouched(id)
	if s := f.state(id); s.Shown == nil || s.Shown.Revision != 1 {
		t.Fatalf("the poll must report the new revision: %+v", s.Shown)
	}
	if got := f.answer(f.card(id), nil); !got.OK {
		t.Fatalf("answer to the new revision: %+v", got)
	}
}

func TestWithdrawnCardIsRefused(t *testing.T) {
	for _, refreshed := range []bool{false, true} {
		f := newFixture(t)
		id := f.ask("", poll("go?"))
		c := f.card(id)
		if _, err := f.svc.Withdraw(operator.WithdrawInput{From: "agent:a", AskID: id}); err != nil {
			t.Fatal(err)
		}
		if refreshed {
			if s := f.state(id); s.Shown == nil || s.Shown.Outcome != operator.OutcomeWithdrawn {
				t.Fatalf("poll: %+v", s.Shown)
			}
		}
		if got := f.answer(c, nil); got.OK || got.Why != whyWithdrawn {
			t.Fatalf("answer (refreshed %v): %+v", refreshed, got)
		}
		if got := f.dismiss(c, nil); got.OK || got.Why != whyWithdrawn {
			t.Fatalf("dismiss (refreshed %v): %+v", refreshed, got)
		}
		if f.reply(id) != "" {
			t.Fatal("something was sent for a withdrawn ask")
		}
	}
}

func TestClosedElsewhereIsRefused(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", poll("go?"))
	c := f.card(id)
	if _, err := f.svc.Answer(operator.AnswerInput{ID: id, Choice: "two"}); err != nil {
		t.Fatal(err)
	}
	if got := f.answer(c, nil); got.OK || got.Why != whyClosed {
		t.Fatalf("answer: %+v", got)
	}
	if got := f.dismiss(c, nil); got.OK || got.Why != whyClosed {
		t.Fatalf("dismiss: %+v", got)
	}
	if text := f.reply(id); !strings.Contains(text, `"choice":"two"`) {
		t.Fatalf("the first answer must stand: %q", text)
	}
	if res := decode[cardResponse](t, f.do("GET", "/api/card?id="+id, nil, nil)); res.Card != nil || res.Outcome != operator.OutcomeClosed {
		t.Fatalf("a closed ask was drawn: %+v", res)
	}
}

func TestExpiredCardIsRefused(t *testing.T) {
	for _, refreshed := range []bool{false, true} {
		f := newFixture(t)
		env := poll("go?")
		env.Expires = f.now.Add(time.Hour).Format(time.RFC3339)
		id := f.ask("", env)
		c := f.card(id)
		f.advance(2 * time.Hour)
		if refreshed {
			if s := f.state(id); len(s.Cards) != 0 || s.Shown == nil || s.Shown.Outcome != operator.OutcomeExpired {
				t.Fatalf("poll: %+v", s)
			}
		}
		if got := f.answer(c, nil); got.OK || got.Why != whyExpired {
			t.Fatalf("answer (refreshed %v): %+v", refreshed, got)
		}
		if got := f.dismiss(c, nil); got.OK || got.Why != whyExpired {
			t.Fatalf("dismiss (refreshed %v): %+v", refreshed, got)
		}
		if strings.Contains(f.reply(id), "choice") {
			t.Fatal("an expired ask was answered")
		}
	}
}

const figureSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10"/></svg>`

func TestCardEditedWithoutARevisionIsRefused(t *testing.T) {
	for _, edited := range []string{"card.md", "plan.svg"} {
		f := newFixture(t)
		card := f.snapshot("s1", "Ship on Friday\n\n![plan](plan.svg)\n", map[string]string{"plan.svg": figureSVG})
		id := f.ask(card, poll("go?"))
		c := f.card(id)
		f.write(filepath.Join(filepath.Dir(card), edited), "AND delete the old bucket\n\n![plan](plan.svg)\n")
		if got := f.answer(c, nil); got.OK || got.Why != whyCardChanged {
			t.Fatalf("%s edited: %+v", edited, got)
		}
		f.untouched(id)
		if fresh := f.card(id); fresh.Problem != whyCardChanged {
			t.Fatalf("a fresh draw must say it cannot be answered: %+v", fresh)
		}
		if got := f.dismiss(c, nil); !got.OK {
			t.Fatalf("an ask with an edited card must be dismissible: %+v", got)
		}
	}
}

func TestMissingCardIsRefusedAndDismissible(t *testing.T) {
	f := newFixture(t)
	card := f.snapshot("s1", "Ship on Friday\n", nil)
	id := f.ask(card, poll("go?"))
	c := f.card(id)
	if err := os.Remove(card); err != nil {
		t.Fatal(err)
	}
	if got := f.answer(c, nil); got.OK || got.Why != whyCardUnreadable {
		t.Fatalf("answer: %+v", got)
	}
	fresh := f.card(id)
	if fresh.Problem != whyCardUnreadable || !strings.Contains(fresh.Note, "could not be read") {
		t.Fatalf("fresh draw: %+v", fresh)
	}
	if got := f.dismiss(fresh, nil); !got.OK {
		t.Fatalf("dismiss: %+v", got)
	}
}

// With no digest recorded at ask time, akagent's own card check passes, so the
// digest of what was drawn is what stops the answer.
func TestCardThatDiffersFromWhatWasDrawnIsRefused(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.root, "card-snapshots", "late")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	card := filepath.Join(dir, "card.md")
	id := f.ask(card, poll("go?"))
	f.write(card, "Ship on Friday\n")
	c := f.card(id)
	f.write(card, "Ship on Friday AND delete the old bucket\n")
	if s := f.state(id); s.Shown == nil || s.Shown.Digest == c.Digest {
		t.Fatalf("the poll must report a different digest: %+v", s.Shown)
	}
	if got := f.answer(c, nil); got.OK || got.Why != whyChanged {
		t.Fatalf("answer: %+v", got)
	}
	f.untouched(id)
	if got := f.answer(f.card(id), nil); !got.OK {
		t.Fatalf("answer to the redrawn card: %+v", got)
	}
}

func TestAnswerWithoutADigestIsRefused(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", poll("go?"))
	if got := f.answer(f.card(id), func(r *request) { r.Digest = "" }); got.OK || got.Why != whyChanged {
		t.Fatalf("answer: %+v", got)
	}
	f.untouched(id)
}

func TestGotItIsRefusedWhenTheNoticeIsNotAsDrawn(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.root, "card-snapshots", "note")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	card := filepath.Join(dir, "card.md")
	id := f.ask(card, operator.Envelope{Type: "ack", Title: "Disk"})
	f.write(card, "Disk is fine\n")
	c := f.card(id)
	f.write(card, "Disk is failing\n")
	if got := f.dismiss(c, func(r *request) { r.Digest = c.Digest }); got.OK || got.Why != whyChanged {
		t.Fatalf("Got it: %+v", got)
	}
	f.untouched(id)
	fresh := f.card(id)
	if got := f.dismiss(fresh, func(r *request) { r.Digest = fresh.Digest }); !got.OK {
		t.Fatalf("Got it on the redrawn notice: %+v", got)
	}
	if f.reply(id) != "" {
		t.Fatal("a notice takes no reply")
	}
}

// A notice takes a note as its answer, through the same checks as any answer.
func TestANoteAnswersANotice(t *testing.T) {
	f := newFixture(t)
	card := f.snapshot("s1", "Disk is fine\n", nil)
	id := f.ask(card, operator.Envelope{Type: "ack", Title: "Disk"})
	c := f.card(id)
	note := func(r *request) { r.Choice, r.Note = "", "check again tomorrow" }
	f.write(card, "Disk is failing\n")
	if got := f.answer(c, note); got.OK {
		t.Fatalf("answered a card that changed: %+v", got)
	}
	f.untouched(id)
	f.write(card, "Disk is fine\n")
	if got := f.answer(c, note); !got.OK {
		t.Fatalf("answer: %+v", got)
	}
	if text := f.reply(id); !strings.Contains(text, `"note":"check again tomorrow","no_choice":true`) {
		t.Fatalf("reply = %q", text)
	}
}

func TestSimultaneousAnswersDeliverOnce(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", poll("go?"))
	c := f.card(id)
	results := make(chan result, 8)
	var wg sync.WaitGroup
	for i := 0; i < cap(results); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := f.do("POST", "/api/answer", request{ID: id, Revision: &c.Revision, Digest: c.Digest, Choice: "one"}, nil)
			var got result
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Error(err)
			}
			results <- got
		}()
	}
	wg.Wait()
	close(results)
	sent := 0
	for got := range results {
		switch {
		case got.OK:
			sent++
		case got.Why != whyClosed:
			t.Errorf("a losing answer was refused as %+v", got)
		}
	}
	if sent != 1 {
		t.Fatalf("%d answers were accepted, want 1", sent)
	}
}

// What the page draws and can send, by kind of ask.

func TestRealCardRendersWithFigureTableAndDetails(t *testing.T) {
	f := newFixture(t)
	card := f.snapshot("s1", `---
id: inbox-test
title: This test card shows how a card reads
options:
  - clear=It was easy
  - hard=Something got in the way
recommended: clear
blocking: false
revision: 2
---

**This is only a test.**

![The path of an answer](path.svg)

| Option | Choose it when |
| --- | --- |
| Easy | You saw the figure |

<details><summary>What is new</summary>

- One thing

</details>
`, map[string]string{"path.svg": figureSVG})
	c := f.card(f.ask(card, poll("How was it?")))
	for _, want := range []string{"<strong>This is only a test.</strong>", `<figure><img src="data:image/svg+xml;base64,`, `alt="The path of an answer"`, "<th>Choose it when</th>", "<td>You saw the figure</td>", "<details><summary>What is new</summary>", "<li>One thing</li>"} {
		if !strings.Contains(c.HTML, want) {
			t.Errorf("missing %q in\n%s", want, c.HTML)
		}
	}
	for _, hidden := range []string{"inbox-test", "recommended: clear", "revision: 2"} {
		if strings.Contains(c.HTML, hidden) {
			t.Errorf("front matter %q is shown", hidden)
		}
	}
	if c.Problem != "" || c.Note != "" {
		t.Errorf("unexpected problem %q note %q", c.Problem, c.Note)
	}
}

func TestAskWithNoCardShowsItsDetail(t *testing.T) {
	f := newFixture(t)
	env := poll("Which day?")
	env.Detail = "Friday is free.\nMonday is not."
	id := f.ask("", env)
	c := f.card(id)
	if c.Title != "Which day?" || c.Detail != env.Detail || c.HTML != "" || len(c.Options) != 2 {
		t.Fatalf("view = %+v", c)
	}
	if got := f.answer(c, func(r *request) { r.Choice, r.Note = "two", "after lunch" }); !got.OK {
		t.Fatalf("answer: %+v", got)
	}
	if text := f.reply(id); !strings.Contains(text, `"choice":"two"`) || !strings.Contains(text, `"note":"after lunch"`) {
		t.Fatalf("reply = %q", text)
	}
}

func TestFreeTextAndMultiAsks(t *testing.T) {
	f := newFixture(t)
	for _, kind := range []string{"text", "provide"} {
		id := f.ask("", operator.Envelope{Type: kind, Title: "What name?"})
		if got := f.answer(f.card(id), func(r *request) { r.Choice, r.Text = "", "call it akmac" }); !got.OK {
			t.Fatalf("%s: %+v", kind, got)
		}
		if text := f.reply(id); !strings.Contains(text, `"text":"call it akmac"`) {
			t.Fatalf("%s reply = %q", kind, text)
		}
	}
	env := poll("Which ones?")
	env.Type, env.Min, env.Max = "multi", 2, 2
	id := f.ask("", env)
	c := f.card(id)
	if got := f.answer(c, func(r *request) { r.Choice, r.Choices = "", []string{"one"} }); got.OK || got.Why != whyError || !strings.Contains(got.Message, "2 through 2") {
		t.Fatalf("too few choices: %+v", got)
	}
	f.untouched(id)
	if got := f.answer(c, func(r *request) { r.Choice, r.Choices = "", []string{"one", "two"} }); !got.OK {
		t.Fatalf("multi: %+v", got)
	}
}

func TestMalformedAskIsShownAnsweredAndDismissed(t *testing.T) {
	f := newFixture(t)
	for _, id := range []string{"ask-broken-1", "ask-broken-2"} {
		if _, _, err := f.svc.Store.CreateMessage(store.Message{ID: id, To: f.svc.Address, From: "agent:a", Text: operator.AskTag + "{not json\u202e", CreatedAt: f.now}); err != nil {
			t.Fatal(err)
		}
	}
	c := f.card("ask-broken-1")
	if !c.Malformed || c.Title != "An ask that could not be read" || !strings.Contains(c.Detail, "{not json?") {
		t.Fatalf("view = %+v", c)
	}
	if got := f.answer(c, func(r *request) { r.Choice, r.Text = "", "please resend" }); !got.OK {
		t.Fatalf("answer: %+v", got)
	}
	if got := f.dismiss(f.card("ask-broken-2"), func(r *request) { r.Note = "unreadable" }); !got.OK {
		t.Fatalf("dismiss: %+v", got)
	}
	if text := f.reply("ask-broken-2"); !strings.Contains(text, `"note":"unreadable"`) {
		t.Fatalf("reply = %q", text)
	}
}

func TestListIsRankedAndUntrustedFieldsAreNeutralized(t *testing.T) {
	f := newFixture(t)
	f.ask("", operator.Envelope{Type: "ack", Title: "a notice"})
	env := poll("pay \u202eno one")
	env.Options[0].Label = "yes\x1b[2J"
	id := f.ask("", env)
	blocking := f.ask("", approval())
	s := f.state("")
	if len(s.Cards) != 3 || s.Cards[0].ID != blocking || !s.Cards[0].Blocking || !s.Cards[1].Notice {
		t.Fatalf("cards = %+v", s.Cards)
	}
	c := f.card(id)
	if c.Title != "pay ?no one" || c.Options[0].Label != "yes?[2J" {
		t.Fatalf("title %q label %q", c.Title, c.Options[0].Label)
	}
}

func TestKillSwitchStopsReadsAndAnswers(t *testing.T) {
	f := newFixture(t)
	id := f.ask("", poll("go?"))
	c := f.card(id)
	f.mu.Lock()
	f.sw = operator.SwitchState{Reason: "marker file exists"}
	f.mu.Unlock()
	if s := f.state(id); s.Disabled == "" || len(s.Cards) != 0 {
		t.Fatalf("state = %+v", s)
	}
	if res := decode[cardResponse](t, f.do("GET", "/api/card?id="+id, nil, nil)); res.Disabled == "" || res.Card != nil {
		t.Fatalf("card = %+v", res)
	}
	if got := f.answer(c, nil); got.OK || got.Why != whyDisabled {
		t.Fatalf("answer = %+v", got)
	}
	if got := f.dismiss(c, nil); got.OK || got.Why != whyDisabled {
		t.Fatalf("dismiss = %+v", got)
	}
	f.untouched(id)
}

// Lifetime.

func TestRunStopsWhenIdle(t *testing.T) {
	f := newFixture(t)
	f.srv.cfg.Idle = 150 * time.Millisecond
	done := make(chan bool, 1)
	go func() {
		idle, err := f.srv.Run(context.Background())
		if err != nil {
			t.Error(err)
		}
		done <- idle
	}()
	select {
	case idle := <-done:
		if !idle {
			t.Fatal("Run returned without reporting the idle limit")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not stop when idle")
	}
	if conn, err := net.DialTimeout("tcp", f.srv.host, time.Second); err == nil {
		_ = conn.Close()
		t.Fatal("the port is still open after the idle stop")
	}
}

func TestRunStopsWhenInterrupted(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() {
		idle, err := f.srv.Run(ctx)
		if err != nil {
			t.Error(err)
		}
		done <- idle
	}()
	resp, err := http.Get(f.srv.URL())
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	cancel()
	select {
	case idle := <-done:
		if idle {
			t.Fatal("an interrupt was reported as idle")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not stop on interrupt")
	}
}

func TestOnlyUseResetsTheIdleClock(t *testing.T) {
	f := newFixture(t)
	past := time.Now().Add(-time.Minute).Round(0)
	set := func() {
		f.srv.mu.Lock()
		f.srv.lastUsed = past
		f.srv.mu.Unlock()
	}
	used := func() bool {
		f.srv.mu.Lock()
		defer f.srv.mu.Unlock()
		return f.srv.lastUsed.After(past)
	}
	set()
	f.do("GET", "/api/state", nil, nil)
	if used() {
		t.Fatal("a background poll counted as use; an open tab would never let the server stop")
	}
	f.do("GET", "/api/state?active=1", nil, func(r *http.Request) { r.Header.Set(keyHeader, "wrong") })
	if used() {
		t.Fatal("a request without the key counted as use")
	}
	f.do("GET", "/api/state?active=1", nil, nil)
	if !used() {
		t.Fatal("a poll after a key press did not count as use")
	}
}

// Safety: every card read the page triggers stays inside the card's snapshot
// folder. A file outside it can be unchanged, edited or gone, and the page's
// answer to all three is the same, because it never looks. The ask has a
// recorded card digest, so it is not answered without the check either.
func TestCardOutsideTheSnapshotsIsNeitherReadNorAnswered(t *testing.T) {
	f := newFixture(t)
	// Not Markdown, so no private copy is kept of it, as with an ask stored by
	// an akagent from before copies were kept.
	outside := filepath.Join(t.TempDir(), "plan.txt")
	f.write(outside, "Ship on Friday\n")
	id := f.ask(outside, poll("go?"))
	states := []struct {
		name  string
		apply func()
	}{
		{"unchanged", func() {}},
		{"edited", func() { f.write(outside, "Ship on Friday AND delete the old bucket\n") }},
		{"deleted", func() {
			if err := os.Remove(outside); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, state := range states {
		state.apply()
		c := f.card(id)
		if c.Problem != "card_unchecked" {
			t.Errorf("%s: the card view says %q, want card_unchecked", state.name, c.Problem)
		}
		if got := f.answer(c, nil); got.OK || got.Why != "card_unchecked" {
			t.Fatalf("%s: answer = %+v, want card_unchecked", state.name, got)
		}
		f.untouched(id)
	}
	if got := f.dismiss(f.card(id), nil); !got.OK {
		t.Fatalf("it must stay dismissible: %+v", got)
	}
}

func TestFiguresTheCheckWouldReadOutsideTheSnapshotFolder(t *testing.T) {
	outsideDir := t.TempDir()
	for _, tc := range []struct {
		name string
		// figure prepares the snapshot folder and returns the image destination.
		figure func(t *testing.T, f *fixture, dir string) string
	}{
		{"absolute path", func(t *testing.T, f *fixture, dir string) string {
			path := filepath.Join(outsideDir, "absolute.svg")
			f.write(path, figureSVG)
			return path
		}},
		{"parent path", func(t *testing.T, f *fixture, dir string) string {
			f.write(filepath.Join(filepath.Dir(dir), "neighbor.svg"), figureSVG)
			return "../neighbor.svg"
		}},
		{"missing parent path", func(t *testing.T, f *fixture, dir string) string {
			return "../nothing.svg"
		}},
		{"symlink out", func(t *testing.T, f *fixture, dir string) string {
			path := filepath.Join(outsideDir, "target.svg")
			f.write(path, figureSVG)
			if err := os.Symlink(path, filepath.Join(dir, "link.svg")); err != nil {
				t.Fatal(err)
			}
			return "link.svg"
		}},
		{"symlinked folder out", func(t *testing.T, f *fixture, dir string) string {
			f.write(filepath.Join(outsideDir, "nested.svg"), figureSVG)
			if err := os.Symlink(outsideDir, filepath.Join(dir, "sub")); err != nil {
				t.Fatal(err)
			}
			return "sub/nested.svg"
		}},
		{"over the page's cap", func(t *testing.T, f *fixture, dir string) string {
			f.write(filepath.Join(dir, "big.svg"), figureSVG+strings.Repeat(" ", maxFigureBytes))
			return "big.svg"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			dir := filepath.Join(f.root, "card-snapshots", "s1")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			card := f.snapshot("s1", "Ship on Friday\n\n![plan]("+tc.figure(t, f, dir)+")\n", nil)
			id := f.ask(card, poll("go?"))
			c := f.card(id)
			if c.Problem != "card_unchecked" {
				t.Errorf("the card view says %q, want card_unchecked", c.Problem)
			}
			if got := f.answer(c, nil); got.OK || got.Why != "card_unchecked" {
				t.Fatalf("answer = %+v, want card_unchecked", got)
			}
			f.untouched(id)
		})
	}
}

// The check still passes for everything that is inside the folder, including a
// figure in a subfolder and one that was already missing when the ask was sent.
func TestFiguresInsideTheSnapshotFolderStillAnswer(t *testing.T) {
	f := newFixture(t)
	dir := filepath.Join(f.root, "card-snapshots", "s1")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	f.write(filepath.Join(dir, "sub", "deep.svg"), figureSVG)
	card := f.snapshot("s1", "![a](plan.svg) ![b](./sub/deep.svg) ![c](never.svg) ![d](https://example.com/x.svg) ![e]("+filepath.Join(dir, "plan.svg")+")\n", map[string]string{"plan.svg": figureSVG})
	id := f.ask(card, poll("go?"))
	c := f.card(id)
	if c.Problem != "" {
		t.Fatalf("the card view says %q", c.Problem)
	}
	f.write(filepath.Join(dir, "sub", "deep.svg"), figureSVG+"<!-- edited -->")
	if got := f.answer(c, nil); got.OK || got.Why != whyCardChanged {
		t.Fatalf("an edited figure in a subfolder: %+v", got)
	}
	f.write(filepath.Join(dir, "sub", "deep.svg"), figureSVG)
	if got := f.answer(f.card(id), nil); !got.OK {
		t.Fatalf("answer: %+v", got)
	}
}

// A notice is closed, not answered, and the terminal does not check its card
// either. "Got it" keeps working for one that names a file elsewhere.
func TestNoticeWithACardOutsideTheSnapshotsIsStillMarkedRead(t *testing.T) {
	f := newFixture(t)
	outside := filepath.Join(t.TempDir(), "report.txt")
	f.write(outside, "Disk is fine\n")
	id := f.ask(outside, operator.Envelope{Type: "ack", Title: "Disk"})
	f.write(outside, "Disk is failing\n")
	c := f.card(id)
	if c.Problem != "" {
		t.Fatalf("the page looked at the file: %q", c.Problem)
	}
	if got := f.dismiss(c, func(r *request) { r.Digest = c.Digest }); !got.OK {
		t.Fatalf("Got it: %+v", got)
	}
}
