package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/genkio/tui/core"
)

type fakeView struct {
	mu     sync.Mutex
	vars   map[string]string
	sent   []signinEvent
	closed bool
}

func (v *fakeView) send(ev signinEvent) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.sent = append(v.sent, ev)
	return nil
}

func (v *fakeView) read(core.Login) (map[string]string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.vars == nil {
		return nil, errors.New("no cookies")
	}
	return v.vars, nil
}

func (v *fakeView) close() {
	v.mu.Lock()
	v.closed = true
	v.mu.Unlock()
}

func (v *fakeView) signedIn(session string) {
	v.mu.Lock()
	v.vars = map[string]string{"SESSION": session}
	v.mu.Unlock()
}

type signinRig struct {
	t      *testing.T
	s      *signins
	view   *fakeView
	saved  []string
	kicked int
	token  string
	seen   string
}

// newSigninRig is a sign-in to "svc", which takes a session called "good".
func newSigninRig(t *testing.T) *signinRig {
	rig := &signinRig{t: t, view: &fakeView{}}
	rig.s = &signins{
		ctx: context.Background(), gate: newWebAuth("hunter2"),
		login: func(app string) (core.Login, bool) { return core.Login{URL: "https://svc.example"}, app == "svc" },
		open: func(_ context.Context, _ string, _, _ int, on func(signinFrame)) (signinView, error) {
			on(signinFrame{JPEG: []byte("picture"), W: 390, H: 700, Host: "svc.example"})
			return rig.view, nil
		},
		try: func(_ context.Context, _ string, vars map[string]string) error {
			if vars["SESSION"] != "good" {
				return errors.New("svc session is stale")
			}
			return nil
		},
		save:  func(vars map[string]string) error { rig.saved = append(rig.saved, vars["SESSION"]); return nil },
		saved: func() { rig.kicked++ },
		idle:  time.Minute,
	}
	t.Cleanup(rig.s.close)
	return rig
}

func signinRequest(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:5000"
	r.Header.Set("X-Forwarded-For", "100.64.0.9")
	r.Header.Set("X-Forwarded-Proto", "https")
	return r
}

func (rig *signinRig) do(r *http.Request) *httptest.ResponseRecorder {
	r.Header.Set(signinHeader, rig.token)
	rec := httptest.NewRecorder()
	rig.s.ServeHTTP(rec, r)
	return rec
}

func (rig *signinRig) start(password string) int {
	r := signinRequest("POST", "/signin/start", url.Values{"app": {"svc"}, "password": {password}}.Encode())
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := rig.do(r)
	var out struct{ Token string }
	if rec.Code == http.StatusOK {
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		rig.token, rig.seen = out.Token, "0"
	}
	return rec.Code
}

// until polls the way the page does, and returns the answer that brought state.
func (rig *signinRig) until(state string) *httptest.ResponseRecorder {
	rig.t.Helper()
	for range 20 {
		rec := rig.do(signinRequest("GET", "/signin/frame?after="+rig.seen, ""))
		rig.seen = rec.Header().Get("X-Seq")
		if rec.Header().Get("X-State") == state {
			return rec
		}
	}
	rig.t.Fatalf("never got to %q", state)
	return nil
}

func TestSigninSavesOnlyASessionTheServiceTakes(t *testing.T) {
	rig := newSigninRig(t)
	if code := rig.start("hunter2"); code != 200 {
		t.Fatalf("start = %d", code)
	}
	rig.until(signinLive)
	if rec := rig.do(signinRequest("GET", "/signin/frame?after=0", "")); rec.Body.String() != "picture" || rec.Header().Get("X-Size") != "390,700" {
		t.Errorf("frame = %q sized %q", rec.Body, rec.Header().Get("X-Size"))
	}
	rig.do(signinRequest("POST", "/signin/input", `[{"t":"down","x":5,"y":6},{"t":"text","text":"abc"}]`))
	if len(rig.view.sent) != 2 || rig.view.sent[0].X != 5 || rig.view.sent[1].Text != "abc" {
		t.Errorf("the page was sent %+v", rig.view.sent)
	}

	rig.view.signedIn("signed out")
	rig.do(signinRequest("POST", "/signin/done", ""))
	if rec := rig.until(signinLive); !strings.Contains(rec.Header().Get("X-Msg"), "stale") {
		t.Errorf("says %q, want why it was not saved", rec.Header().Get("X-Msg"))
	}
	if len(rig.saved) != 0 {
		t.Fatal("a session the service refused replaced the one we had")
	}

	rig.view.signedIn("good")
	rig.do(signinRequest("POST", "/signin/done", ""))
	rig.until(signinDone)
	rig.s.close()
	if len(rig.saved) != 1 || rig.kicked != 1 || !rig.view.closed {
		t.Errorf("saved %v, fetches %d, browser closed %t", rig.saved, rig.kicked, rig.view.closed)
	}
}

func TestSigninStillSignedInNeedsNothing(t *testing.T) {
	rig := newSigninRig(t)
	rig.view.signedIn("good")
	rig.start("hunter2")
	rec := rig.until(signinDone)
	if len(rig.saved) != 1 {
		t.Errorf("saved %v", rig.saved)
	}
	if rec.Body.Len() != 0 {
		t.Error("a finished session still shows its last picture")
	}
}

func TestSigninIsGuarded(t *testing.T) {
	rig := newSigninRig(t)
	if code := rig.start("wrong"); code != http.StatusUnauthorized || rig.s.run != nil {
		t.Errorf("a wrong password = %d", code)
	}
	form := url.Values{"app": {"svc"}, "password": {"hunter2"}}.Encode()
	for name, change := range map[string]func(*http.Request){
		"a tailnet peer over http": func(r *http.Request) {
			r.RemoteAddr = "100.64.0.9:5000"
			r.Header.Del("X-Forwarded-For")
			r.Header.Del("X-Forwarded-Proto")
		},
		"one claiming https": func(r *http.Request) { r.RemoteAddr = "100.64.0.9:5000" },
		"a proxy over http":  func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "http") },
	} {
		r := signinRequest("POST", "/signin/start", form)
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		change(r)
		if rec := rig.do(r); rec.Code != http.StatusForbidden {
			t.Errorf("%s = %d, want 403", name, rec.Code)
		}
	}

	rig.start("hunter2")
	first := rig.token
	rig.until(signinLive)
	for _, path := range []string{"/signin/frame?after=0", "/signin/input", "/signin/done"} {
		rig.token = "guess"
		if rec := rig.do(signinRequest("POST", path, "[]")); rec.Code != http.StatusGone {
			t.Errorf("%s without the token = %d", path, rec.Code)
		}
	}
	rig.start("hunter2")
	if rig.token == first {
		t.Fatal("a second start did not replace the first")
	}
	rig.token = first
	if rec := rig.do(signinRequest("GET", "/signin/frame?after=0", "")); rec.Code != http.StatusGone {
		t.Errorf("the replaced session's token = %d", rec.Code)
	}

	rig.s.close()
	rig.s.gate = nil
	if code := rig.start("hunter2"); code != http.StatusForbidden {
		t.Errorf("with no password set = %d", code)
	}
}

func TestSigninClosesWhenIdle(t *testing.T) {
	rig := newSigninRig(t)
	rig.s.idle = 20 * time.Millisecond
	rig.start("hunter2")
	rig.until(signinClosed)
	rig.s.close()
	if !rig.view.closed {
		t.Error("the browser was left open")
	}
}

func TestSigninPage(t *testing.T) {
	rig := newSigninRig(t)
	if rec := rig.do(signinRequest("GET", "/signin?app=svc", "")); rec.Code != 200 || !strings.Contains(rec.Body.String(), `value="svc"`) {
		t.Errorf("page = %d", rec.Code)
	}
	if rec := rig.do(signinRequest("GET", "/signin?app=other", "")); rec.Code != 404 {
		t.Errorf("an unknown service = %d", rec.Code)
	}
}

func TestStaleLoginGetsALink(t *testing.T) {
	c := newTestCache(t)
	c.setStatus("x", appStatus{Err: "x", Stale: true})
	c.setStatus(xForYouApp, appStatus{Err: "x", Stale: true})
	c.setStatus("reddit", appStatus{Err: "timeout"})
	stale := c.staleLogins([]string{"x", xForYouApp, "reddit"})
	html := renderInput(t, pageInput{apps: []string{"x"}, now: time.Now(), warn: "x session is stale", staleLogins: stale})
	if n := strings.Count(html, `class="signin" href="/signin?app=`); n != 1 || !strings.Contains(html, `href="/signin?app=x"`) {
		t.Errorf("%d links for %v, want x's alone", n, stale)
	}
}
