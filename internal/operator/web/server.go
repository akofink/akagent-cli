// Package web serves the operator inbox as a page on the loopback interface:
// one card at a time, with its figures, answered, noted or dismissed in place.
//
// The page acts as the operator, so every request passes the same guards: the
// listener is bound to 127.0.0.1, the Host header must name that exact
// listener, a foreign Origin or a cross-site fetch is refused, and every API
// call carries a per-run secret in a header. Ask state lives only in the
// message store; each request reads it through operator.Service.
package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/akofink/akagent-cli/internal/operator"
	"github.com/akofink/akagent-cli/internal/store"
)

//go:embed page.html
var pageHTML string

const (
	keyHeader        = "X-Akagent-Key"
	noncePlaceholder = "__NONCE__"
	maxRequestBytes  = 64 << 10
)

// Config is what a Server needs from its caller.
type Config struct {
	// Open opens the operator service. It is called for every request, so a
	// store that comes back is picked up.
	Open func() (*operator.Service, error)
	// Switch reports the kill switch. It is checked on every request.
	Switch func() operator.SwitchState
	// StateRoot is the akagent state root. Card files are drawn only from
	// snapshot folders under it.
	StateRoot string
	// Idle is how long the server runs with nobody using the page.
	Idle time.Duration
	// Card, when set, is the id of the ask the page opens on. When that ask is
	// no longer open, the page says so and opens no other card until the
	// operator asks for one.
	Card string
}

// Server is one run of the page.
type Server struct {
	cfg          Config
	snapshotRoot string
	listener     net.Listener
	host         string // the exact Host header this listener answers to
	key          string
	confirmKey   []byte

	mu       sync.Mutex // serializes API requests; guards ticket and lastUsed
	ticket   string
	lastUsed time.Time
}

func randomToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// New binds a random port on 127.0.0.1 and prepares the run's secrets. Call Run
// to serve and Close if Run is never called.
func New(cfg Config) (*Server, error) {
	key, err := randomToken()
	if err != nil {
		return nil, err
	}
	ticket, err := randomToken()
	if err != nil {
		return nil, err
	}
	confirmKey, err := randomToken()
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	return &Server{
		cfg: cfg, snapshotRoot: filepath.Join(cfg.StateRoot, snapshotDirName), listener: listener,
		host: "127.0.0.1:" + strconv.Itoa(port), key: key, confirmKey: []byte(confirmKey), ticket: ticket, lastUsed: time.Now(),
	}, nil
}

// URL is the page's address. It carries no secret.
func (s *Server) URL() string { return "http://" + s.host + "/" }

// LaunchURL is the address that opens the page. Its fragment holds a ticket
// that the page exchanges, once, for the run's secret. A fragment is never
// sent to a server or in a referrer, and a ticket that was used is worth
// nothing in browser history or a process listing. It also names cfg.Card,
// which is not a secret.
func (s *Server) LaunchURL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	launch := s.URL() + "#t=" + s.ticket
	if s.cfg.Card != "" {
		launch += "&c=" + url.QueryEscape(s.cfg.Card)
	}
	return launch
}

// Close releases the listener.
func (s *Server) Close() error { return s.listener.Close() }

// Run serves until ctx ends or nobody has used the page for cfg.Idle. It
// reports whether the idle limit was the reason.
func (s *Server) Run(ctx context.Context) (idle bool, err error) {
	srv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    16 << 10,
		// Request details never reach a log.
		ErrorLog: log.New(io.Discard, "", 0),
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(s.listener) }()
	tick := time.NewTicker(min(s.cfg.Idle/4+time.Millisecond, 5*time.Second))
	defer tick.Stop()
	s.touch()
loop:
	for {
		select {
		case err := <-served:
			return false, err
		case <-ctx.Done():
			break loop
		case <-tick.C:
			s.mu.Lock()
			idle = time.Since(s.lastUsed.Round(0)) >= s.cfg.Idle
			s.mu.Unlock()
			if idle {
				break loop
			}
		}
	}
	// Let a request that is already sending an answer finish.
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		_ = srv.Close()
	}
	<-served
	return idle, nil
}

func (s *Server) touch() {
	s.mu.Lock()
	// Wall-clock time, so hours asleep count as idle.
	s.lastUsed = time.Now().Round(0)
	s.mu.Unlock()
}

func securityHeaders(h http.Header, csp string) {
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
}

const lockedCSP = "default-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"

func pageCSP(nonce string) string {
	return lockedCSP + "; script-src 'nonce-" + nonce + "'; style-src 'nonce-" + nonce + "'; img-src data:; connect-src 'self'"
}

func reply(w http.ResponseWriter, status int, body any) {
	securityHeaders(w.Header(), lockedCSP)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func refuseRequest(w http.ResponseWriter, status int, why string) {
	reply(w, status, map[string]string{"error": why})
}

// ServeHTTP applies the guards, then routes.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A rebound DNS name arrives with its own name here.
	if r.Host != s.host || (r.URL.Host != "" && r.URL.Host != s.host) {
		refuseRequest(w, http.StatusForbidden, "wrong host")
		return
	}
	if r.Method == http.MethodOptions {
		refuseRequest(w, http.StatusForbidden, "no cross-origin access")
		return
	}
	if r.URL.Path == "/" {
		if r.Method != http.MethodGet {
			refuseRequest(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.servePage(w)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		refuseRequest(w, http.StatusNotFound, "not found")
		return
	}
	origins, sites := r.Header.Values("Origin"), r.Header.Values("Sec-Fetch-Site")
	post := r.Method == http.MethodPost
	if len(origins) > 1 || (len(origins) == 1 && origins[0] != "http://"+s.host) || (post && len(origins) == 0) ||
		len(sites) > 1 || (len(sites) == 1 && sites[0] != "same-origin") {
		refuseRequest(w, http.StatusForbidden, "cross-origin")
		return
	}
	if post {
		if media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || media != "application/json" {
			refuseRequest(w, http.StatusUnsupportedMediaType, "json only")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	}
	if r.URL.Path == "/api/session" {
		if !post {
			refuseRequest(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		s.session(w, r)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get(keyHeader)), []byte(s.key)) != 1 {
		refuseRequest(w, http.StatusUnauthorized, "wrong or missing key")
		return
	}
	get := r.Method == http.MethodGet
	switch {
	case r.URL.Path == "/api/state" && get:
		query := r.URL.Query()
		if query.Get("active") == "1" {
			s.touch()
		}
		reply(w, http.StatusOK, s.locked(func() any { return s.state(query.Get("shown")) }))
	case r.URL.Path == "/api/card" && get:
		s.touch()
		reply(w, http.StatusOK, s.locked(func() any { return s.card(r.URL.Query().Get("id")) }))
	case r.URL.Path == "/api/answer" && post, r.URL.Path == "/api/dismiss" && post:
		var req request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ID == "" || req.Revision == nil {
			refuseRequest(w, http.StatusBadRequest, "bad request")
			return
		}
		s.touch()
		if r.URL.Path == "/api/answer" {
			reply(w, http.StatusOK, s.locked(func() any { return s.answer(req) }))
		} else {
			reply(w, http.StatusOK, s.locked(func() any { return s.dismiss(req) }))
		}
	default:
		refuseRequest(w, http.StatusNotFound, "not found")
	}
}

func (s *Server) locked(f func() any) any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return f()
}

func (s *Server) servePage(w http.ResponseWriter) {
	nonce, err := randomToken()
	if err != nil {
		refuseRequest(w, http.StatusInternalServerError, "no randomness")
		return
	}
	securityHeaders(w.Header(), pageCSP(nonce))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, strings.ReplaceAll(pageHTML, noncePlaceholder, nonce))
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Ticket string `json:"ticket"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		refuseRequest(w, http.StatusBadRequest, "bad request")
		return
	}
	s.mu.Lock()
	ok := s.ticket != "" && subtle.ConstantTimeCompare([]byte(req.Ticket), []byte(s.ticket)) == 1
	if ok {
		s.ticket = ""
		s.lastUsed = time.Now().Round(0)
	}
	s.mu.Unlock()
	if !ok {
		refuseRequest(w, http.StatusUnauthorized, "wrong or used ticket")
		return
	}
	reply(w, http.StatusOK, map[string]string{"key": s.key})
}

// Reasons the page knows how to explain. Anything else is whyError with a
// message.
const (
	whyChanged        = "changed"
	whyWithdrawn      = "withdrawn"
	whyClosed         = "closed"
	whyExpired        = "expired"
	whyCardChanged    = "card_changed"
	whyCardUnreadable = "card_unreadable"
	whyCardUnchecked  = "card_unchecked"
	whyCardTooLarge   = "card_too_large"
	whyConfirm        = "confirm"
	whyDisabled       = "disabled"
	whyError          = "error"
)

type summary struct {
	ID       string `json:"id"`
	Revision uint64 `json:"revision"`
	Title    string `json:"title"`
	From     string `json:"from"`
	Blocking bool   `json:"blocking"`
	Notice   bool   `json:"notice"`
}

type shownState struct {
	ID       string           `json:"id"`
	Outcome  operator.Outcome `json:"outcome"`
	Revision uint64           `json:"revision"`
	Digest   string           `json:"digest,omitempty"`
}

type stateView struct {
	Disabled string      `json:"disabled,omitempty"`
	Error    string      `json:"error,omitempty"`
	Notice   string      `json:"notice,omitempty"`
	Cards    []summary   `json:"cards"`
	Shown    *shownState `json:"shown,omitempty"`
}

// cardView is one ask as the page draws it. Every string is neutralized, and
// only HTML is markup.
type cardView struct {
	ID          string            `json:"id"`
	Revision    uint64            `json:"revision"`
	Digest      string            `json:"digest"`
	From        string            `json:"from"`
	Address     string            `json:"address"`
	Type        string            `json:"type"`
	Kind        string            `json:"kind"`
	Blocking    bool              `json:"blocking"`
	Malformed   bool              `json:"malformed"`
	Secret      bool              `json:"secret"`
	Title       string            `json:"title"`
	Detail      string            `json:"detail"`
	Options     []operator.Option `json:"options"`
	Recommended []string          `json:"recommended"`
	Min         int               `json:"min"`
	Max         int               `json:"max"`
	Expires     string            `json:"expires"`
	Default     string            `json:"default"`
	HTML        string            `json:"html"`
	Note        string            `json:"note"`
	// Problem is whyCardChanged, whyCardUnreadable, whyCardUnchecked or
	// whyCardTooLarge when an answer would be refused for the card file.
	Problem string `json:"problem,omitempty"`
}

// outcomeUnknown is an id with no ask behind it in this inbox.
const outcomeUnknown operator.Outcome = "unknown"

type cardResponse struct {
	Disabled string           `json:"disabled,omitempty"`
	Error    string           `json:"error,omitempty"`
	Outcome  operator.Outcome `json:"outcome,omitempty"`
	Card     *cardView        `json:"card,omitempty"`
}

type request struct {
	ID       string   `json:"id"`
	Revision *uint64  `json:"revision"`
	Digest   string   `json:"digest"`
	Choice   string   `json:"choice"`
	Choices  []string `json:"choices"`
	Text     string   `json:"text"`
	Note     string   `json:"note"`
	Confirm  string   `json:"confirm"`
}

type result struct {
	OK      bool   `json:"ok"`
	Why     string `json:"why,omitempty"`
	Message string `json:"message,omitempty"`
	Confirm string `json:"confirm,omitempty"`
}

// service checks the kill switch before the store is touched.
func (s *Server) service() (svc *operator.Service, disabled string, err error) {
	if sw := s.cfg.Switch(); !sw.Enabled {
		return nil, sw.Reason, nil
	}
	svc, err = s.cfg.Open()
	return svc, "", err
}

func errMessage(err error) string {
	return operator.Neutralize(err.Error(), 500)
}

func (s *Server) state(shown string) stateView {
	view := stateView{Cards: []summary{}}
	svc, disabled, err := s.service()
	if disabled != "" || err != nil {
		view.Disabled = disabled
		if err != nil {
			view.Error = errMessage(err)
		}
		return view
	}
	list, err := svc.List()
	if err != nil {
		view.Error = errMessage(err)
		return view
	}
	view.Notice = list.Banner
	for _, it := range list.Items {
		view.Cards = append(view.Cards, summary{ID: it.ID, Revision: it.Revision, Title: titleOf(it), From: senderOf(it), Blocking: it.Blocking, Notice: it.Type == "ack" && !it.Malformed})
	}
	if shown == "" {
		return view
	}
	outcome, err := svc.Outcome(shown)
	if err != nil {
		view.Error = errMessage(err)
		return view
	}
	view.Shown = &shownState{ID: shown, Outcome: outcome}
	if outcome == operator.OutcomeOpen {
		it, lerr := svc.Lookup(shown)
		if lerr != nil {
			view.Error, view.Shown = errMessage(lerr), nil
			return view
		}
		// Polled every second or two: the digest needs the files, not a rendering.
		view.Shown.Revision, view.Shown.Digest = it.Revision, loadCard(s.snapshotRoot, it).Digest
	}
	return view
}

func titleOf(it operator.Item) string {
	if it.Malformed {
		return "An ask that could not be read"
	}
	return operator.Neutralize(it.Title, operator.MaxTitleRunes)
}

func senderOf(it operator.Item) string {
	name := it.FromName
	if name == "" {
		name = it.From
	}
	return operator.Neutralize(name, 120)
}

func cardProblem(err error) string {
	switch {
	case operator.IsCardChanged(err):
		return whyCardChanged
	case operator.IsCardUnreadable(err):
		return whyCardUnreadable
	case operator.IsCardUnchecked(err):
		return whyCardUnchecked
	}
	return ""
}

func (s *Server) card(id string) cardResponse {
	svc, disabled, err := s.service()
	if disabled != "" {
		return cardResponse{Disabled: disabled}
	}
	if err != nil {
		return cardResponse{Error: errMessage(err)}
	}
	outcome, err := svc.Outcome(id)
	if store.IsKind(err, store.KindNotFound) {
		return cardResponse{Outcome: outcomeUnknown}
	}
	if err != nil {
		return cardResponse{Error: errMessage(err)}
	}
	if outcome != operator.OutcomeOpen {
		return cardResponse{Outcome: outcome}
	}
	it, err := svc.Lookup(id)
	if err != nil {
		return cardResponse{Error: errMessage(err)}
	}
	drawn := drawCard(s.snapshotRoot, it)
	view := &cardView{
		ID: it.ID, Revision: it.Revision, Digest: drawn.Digest, From: senderOf(it), Address: operator.Neutralize(it.From, 128),
		Type: it.Type, Kind: operator.Neutralize(it.Kind, 16), Blocking: it.Blocking, Malformed: it.Malformed, Secret: it.Secret,
		Title: titleOf(it), Detail: neutralize(it.Detail), Options: []operator.Option{}, Recommended: it.Recommended,
		Min: it.Envelope.Min, Max: it.Envelope.Max, Expires: operator.Neutralize(it.Expires, 40), Default: operator.Neutralize(it.Default, 80),
		HTML: drawn.HTML, Note: drawn.Note,
	}
	if view.Recommended == nil {
		view.Recommended = []string{}
	}
	for _, o := range it.Options {
		view.Options = append(view.Options, operator.Option{Key: o.Key, Label: operator.Neutralize(o.Label, 160)})
	}
	if it.Malformed {
		// The whole message is all there is to read.
		view.Detail = neutralize(it.Title)
	} else {
		view.Problem = cardProblem(it.CardProblem(cardReader(s.snapshotRoot, it.Artifact)))
		// A notice is marked read, not answered, so a file the page cannot
		// check does not hold it, as in the terminal.
		if view.Problem == whyCardUnchecked && it.Type == "ack" {
			view.Problem = ""
		}
		if view.Problem == "" && drawn.TooLarge && it.Type != "ack" {
			view.Problem = whyCardTooLarge
		}
	}
	return cardResponse{Outcome: outcome, Card: view}
}

// confirmToken binds a confirmation to the exact action it was shown for.
func (s *Server) confirmToken(action string, req request) string {
	req.Confirm = ""
	body, _ := json.Marshal(req)
	mac := hmac.New(sha256.New, s.confirmKey)
	mac.Write([]byte(action + "\x00"))
	mac.Write(body)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) confirmed(action string, req request) bool {
	return req.Confirm != "" && hmac.Equal([]byte(req.Confirm), []byte(s.confirmToken(action, req)))
}

// inspect loads the ask a request is about and refuses it unless it is open
// and still at the revision that was drawn.
func (s *Server) inspect(req request) (*operator.Service, operator.Item, *result) {
	svc, disabled, err := s.service()
	if disabled != "" {
		return nil, operator.Item{}, &result{Why: whyDisabled, Message: operator.Neutralize(disabled, 500)}
	}
	if err != nil {
		return nil, operator.Item{}, &result{Why: whyError, Message: errMessage(err)}
	}
	outcome, err := svc.Outcome(req.ID)
	if err != nil {
		return nil, operator.Item{}, &result{Why: whyError, Message: errMessage(err)}
	}
	if outcome != operator.OutcomeOpen {
		return nil, operator.Item{}, &result{Why: string(outcome)}
	}
	it, err := svc.Lookup(req.ID)
	if err != nil {
		return nil, operator.Item{}, &result{Why: whyError, Message: errMessage(err)}
	}
	if it.Revision != *req.Revision {
		return nil, operator.Item{}, &result{Why: whyChanged}
	}
	return svc, it, nil
}

var errNotAsDrawn = errors.New("the card is not what was drawn")

// failure explains an error from the service. The ask may have moved between
// the checks and the write, so its current state is read again first.
func failure(svc *operator.Service, req request, err error) result {
	if outcome, oerr := svc.Outcome(req.ID); oerr == nil && outcome != operator.OutcomeOpen {
		return result{Why: string(outcome)}
	}
	if errors.Is(err, errNotAsDrawn) {
		return result{Why: whyChanged}
	}
	if problem := cardProblem(err); problem != "" {
		return result{Why: problem}
	}
	if it, lerr := svc.Lookup(req.ID); lerr == nil && it.Revision != *req.Revision {
		return result{Why: whyChanged}
	}
	return result{Why: whyError, Message: errMessage(err)}
}

func (s *Server) answer(req request) result {
	svc, it, refused := s.inspect(req)
	if refused != nil {
		return *refused
	}
	if !it.Malformed {
		if problem := cardProblem(it.CardProblem(cardReader(s.snapshotRoot, it.Artifact))); problem != "" {
			return result{Why: problem}
		}
	}
	asDrawn := func() error {
		if loadCard(s.snapshotRoot, it).Digest != req.Digest {
			return errNotAsDrawn
		}
		return nil
	}
	drawn := drawCard(s.snapshotRoot, it)
	if drawn.Digest != req.Digest {
		return result{Why: whyChanged}
	}
	if drawn.TooLarge {
		return result{Why: whyCardTooLarge}
	}
	if it.Blocking && it.Kind == "approval" && !s.confirmed("answer", req) {
		return result{Why: whyConfirm, Confirm: s.confirmToken("answer", req)}
	}
	_, err := svc.Answer(operator.AnswerInput{ID: req.ID, ExpectedRevision: req.Revision, Choice: req.Choice, Choices: req.Choices, Text: req.Text, Note: req.Note, ReadCard: cardReader(s.snapshotRoot, it.Artifact), Precheck: asDrawn})
	if err != nil {
		return failure(svc, req, err)
	}
	return result{OK: true}
}

// dismiss closes an ask without answering it. A request that carries a digest
// ("Got it" on a notice) is also held to what was drawn; a plain dismiss is
// not, so an ask whose card changed or is gone can always be closed.
func (s *Server) dismiss(req request) result {
	svc, it, refused := s.inspect(req)
	if refused != nil {
		return *refused
	}
	if req.Digest != "" && loadCard(s.snapshotRoot, it).Digest != req.Digest {
		return result{Why: whyChanged}
	}
	if it.Blocking && !s.confirmed("dismiss", req) {
		return result{Why: whyConfirm, Confirm: s.confirmToken("dismiss", req)}
	}
	if _, err := svc.DismissRevision(req.ID, req.Note, req.Revision); err != nil {
		return failure(svc, req, err)
	}
	return result{OK: true}
}
