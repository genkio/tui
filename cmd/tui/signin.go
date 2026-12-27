package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/netip"
	"net/url"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genkio/tui/core"
)

// Signing in to a service from the page: the login browser opens on this
// machine, the page shows its picture and sends back what is done to it, and
// the session it ends up with is saved the way `tui <app> --auth` saves one.
//
// Whoever drives it holds a browser with every service's login in it, so
// starting one asks for the password whatever cookie or tailnet the request
// came with, and only over https. What that gives back is a token for the one
// session, which everything after it must carry.
const (
	signinIdle  = 5 * time.Minute
	signinLimit = 20 * time.Minute
	// How long the page is given to refresh its own cookies before we look at
	// whether the profile was still signed in.
	signinSettle = 4 * time.Second
	signinPoll   = 20 * time.Second
	signinHeader = "X-Signin"
)

// The states a session goes through. The last two are final.
const (
	signinOpening  = "opening"
	signinChecking = "checking"
	signinLive     = "live"
	signinSaving   = "saving"
	signinDone     = "done"
	signinClosed   = "closed"
)

type signins struct {
	ctx  context.Context
	gate *webAuth

	login  func(app string) (core.Login, bool)
	open   func(ctx context.Context, loginURL string, w, h int, on func(signinFrame)) (signinView, error)
	try    func(ctx context.Context, app string, vars map[string]string) error
	save   func(vars map[string]string) error
	saved  func()
	settle time.Duration
	idle   time.Duration

	starting sync.Mutex
	mu       sync.Mutex
	run      *signinRun
}

func newSignins(ctx context.Context, root string, gate *webAuth, saved func()) *signins {
	return &signins{
		ctx: ctx, gate: gate, login: loginOf, open: openLoginView,
		try: func(ctx context.Context, app string, vars map[string]string) error {
			return tryLogin(ctx, root, app, vars)
		},
		save: core.UpsertUserEnv, saved: saved, settle: signinSettle, idle: signinIdle,
	}
}

// signinApps is what the page offers to sign in to: nothing without a password
// to ask for first.
func signinApps() []string {
	if webGate == nil {
		return nil
	}
	out := make([]string, 0, len(pluginLogins))
	for app := range pluginLogins {
		out = append(out, app)
	}
	for _, app := range customs.scan() {
		if _, ok := loginOf(app); ok {
			out = append(out, app)
		}
	}
	slices.Sort(out)
	return out
}

// tryLogin asks the service for one item with a session that is not saved yet.
// Having cookies says nothing: a signed-out browser has them too.
func tryLogin(ctx context.Context, root, app string, vars map[string]string) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if p, ok := customs.lookup(app); ok {
		_, _, err := fetchCustom(ctx, p, vars[cookieVar(app)], 1, time.Now())
		return err
	}
	cmd := exec.CommandContext(ctx, self(), app, "--json", "--max", "1")
	cmd.Env = appEnv(filepath.Join(root, "plugins", app))
	for k, v := range vars {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return errors.New(firstLine(msg))
		}
		return err
	}
	return nil
}

type signinRun struct {
	app    string
	token  string
	cancel context.CancelFunc
	ended  chan struct{}
	finish chan struct{}

	mu      sync.Mutex
	view    signinView
	state   string
	msg     string
	frame   signinFrame
	seq     int // bumped by a new state or a new frame
	drawn   int // the seq the frame came with
	changed chan struct{}
	touched time.Time
}

func (r *signinRun) bump() {
	r.seq++
	close(r.changed)
	r.changed = make(chan struct{})
}

func (r *signinRun) set(state, msg string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state, r.msg = state, msg
	if state == signinDone || state == signinClosed {
		r.frame, r.view = signinFrame{}, nil
	}
	r.bump()
}

func (r *signinRun) draw(f signinFrame) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state == signinDone || r.state == signinClosed {
		return
	}
	r.frame = f
	r.bump()
	r.drawn = r.seq
}

func (r *signinRun) touch() {
	r.mu.Lock()
	r.touched = time.Now()
	r.mu.Unlock()
}

func (r *signinRun) idleFor() time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Since(r.touched)
}

// start replaces whatever session was open: a page that was reloaded has lost
// its token, and the browser profile can only be open once.
func (s *signins) start(app string, w, h int) *signinRun {
	s.starting.Lock()
	defer s.starting.Unlock()
	s.close()
	ctx, cancel := context.WithTimeout(s.ctx, signinLimit)
	r := &signinRun{
		app: app, token: rand.Text(), cancel: cancel, state: signinOpening, touched: time.Now(),
		ended: make(chan struct{}), finish: make(chan struct{}, 1), changed: make(chan struct{}),
	}
	s.mu.Lock()
	s.run = r
	s.mu.Unlock()
	go s.drive(ctx, r, w, h)
	return r
}

// close ends the open session, if any, and waits for its browser to go.
func (s *signins) close() {
	s.mu.Lock()
	r := s.run
	s.mu.Unlock()
	if r != nil {
		r.cancel()
		<-r.ended
	}
}

func (s *signins) drive(ctx context.Context, r *signinRun, w, h int) {
	defer close(r.ended)
	defer r.cancel()
	login, _ := s.login(r.app)
	view, err := s.open(ctx, login.URL, w, h, r.draw)
	if err != nil {
		logf("sign in to %s: %v", r.app, err)
		r.set(signinClosed, "could not open the login browser: "+err.Error())
		return
	}
	defer view.close()
	r.mu.Lock()
	r.view = view
	r.mu.Unlock()

	// The profile may still be signed in, with only the copy we hold expired.
	r.set(signinChecking, "")
	select {
	case <-ctx.Done():
	case <-time.After(s.settle):
	}
	if s.keep(ctx, r, view, login) == nil {
		return
	}
	r.set(signinLive, "")

	tick := time.NewTicker(min(s.idle, 5*time.Second))
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			r.set(signinClosed, "the login browser was closed")
			return
		case <-tick.C:
			if r.idleFor() > s.idle {
				r.set(signinClosed, "the login browser was closed after sitting idle")
				return
			}
		case <-r.finish:
			r.set(signinSaving, "")
			err := s.keep(ctx, r, view, login)
			if err == nil {
				return
			}
			logf("sign in to %s: %v", r.app, err)
			r.touch()
			r.set(signinLive, "not saved: "+err.Error())
		}
	}
}

// keep saves the browser's session if the service takes it. What was saved
// before stays until then.
func (s *signins) keep(ctx context.Context, r *signinRun, view signinView, login core.Login) error {
	vars, err := view.read(login)
	if err != nil {
		return err
	}
	if err := s.try(ctx, r.app, vars); err != nil {
		return err
	}
	if err := s.save(vars); err != nil {
		return err
	}
	logf("signed in to %s from the web UI", r.app)
	r.set(signinDone, "")
	s.saved()
	return nil
}

func (s *signins) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.URL.Path == "/signin" {
		s.page(w, r)
		return
	}
	if why := s.refusal(r); why != "" {
		http.Error(w, why, http.StatusForbidden)
		return
	}
	if r.URL.Path == "/signin/start" {
		s.handleStart(w, r)
		return
	}
	s.mu.Lock()
	run := s.run
	s.mu.Unlock()
	if run == nil || subtle.ConstantTimeCompare([]byte(r.Header.Get(signinHeader)), []byte(run.token)) != 1 {
		http.Error(w, "that sign-in is over; start again", http.StatusGone)
		return
	}
	if r.URL.Path == "/signin/frame" {
		run.handleFrame(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	switch r.URL.Path {
	case "/signin/input":
		run.handleInput(w, r)
	case "/signin/done":
		run.touch()
		select {
		case run.finish <- struct{}{}:
		default:
		}
	case "/signin/cancel":
		run.cancel()
	default:
		http.NotFound(w, r)
	}
}

// refusal is why this request may not go near a login browser, if it may not.
func (s *signins) refusal(r *http.Request) string {
	if s.gate == nil {
		return "set " + webPasswordEnv + " first: signing in from here has to be behind a password"
	}
	if !private(r) {
		return "open this page over https to sign in: what you type would cross the network in the clear"
	}
	return ""
}

// private reports whether nobody between the browser and here can read along: a
// proxy on this machine that was reached over https, or this machine itself.
func private(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !remote.Addr().Unmap().IsLoopback() {
		return false
	}
	return r.Header.Get("X-Forwarded-Proto") == "https" || direct(r)
}

func (s *signins) handleStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	app := r.FormValue("app")
	if _, ok := s.login(app); !ok {
		http.Error(w, "no such service to sign in to", http.StatusBadRequest)
		return
	}
	if status, msg := s.gate.checkPassword(r.FormValue("password")); msg != "" {
		http.Error(w, msg, status)
		return
	}
	size := func(name string, low, high int) int {
		n, _ := strconv.Atoi(r.FormValue(name))
		return min(max(n, low), high)
	}
	run := s.start(app, size("w", 320, 1280), size("h", 480, 1280))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"token": run.token})
}

// handleFrame waits for something newer than ?after and answers with it: the
// state in the headers, and the picture when that is what changed.
func (r *signinRun) handleFrame(w http.ResponseWriter, req *http.Request) {
	after, _ := strconv.Atoi(req.URL.Query().Get("after"))
	late := time.NewTimer(signinPoll)
	defer late.Stop()
	for {
		r.mu.Lock()
		seq, drawn, state, msg, frame, changed := r.seq, r.drawn, r.state, r.msg, r.frame, r.changed
		r.mu.Unlock()
		if seq <= after {
			select {
			case <-changed:
				continue
			case <-late.C:
			case <-req.Context().Done():
				return
			}
		}
		h := w.Header()
		h.Set("X-Seq", strconv.Itoa(seq))
		h.Set("X-State", state)
		h.Set("X-Msg", url.PathEscape(msg))
		h.Set("X-Host", url.PathEscape(frame.Host))
		if drawn <= after || len(frame.JPEG) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h.Set("X-Size", fmt.Sprintf("%g,%g", frame.W, frame.H))
		h.Set("Content-Type", "image/jpeg")
		_, _ = w.Write(frame.JPEG)
		return
	}
}

func (r *signinRun) handleInput(w http.ResponseWriter, req *http.Request) {
	var events []signinEvent
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 64<<10)).Decode(&events); err != nil {
		http.Error(w, "unreadable input", http.StatusBadRequest)
		return
	}
	r.touch()
	r.mu.Lock()
	view := r.view
	r.mu.Unlock()
	if view == nil {
		http.Error(w, "the login browser is not open", http.StatusConflict)
		return
	}
	for _, ev := range events {
		// Not logged, and not echoed: what was typed may be a password.
		if err := view.send(ev); err != nil {
			http.Error(w, "the login browser did not take that", http.StatusBadGateway)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

//go:embed signin.tmpl
var signinSrc string

var signinTmpl = template.Must(template.New("signin").Parse(signinSrc))

func (s *signins) page(w http.ResponseWriter, r *http.Request) {
	app := r.URL.Query().Get("app")
	if _, ok := s.login(app); !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = signinTmpl.Execute(w, struct{ App, Refusal string }{app, s.refusal(r)})
}
