package core

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/storage"
	"github.com/chromedp/chromedp"
)

// FindChromium returns the path to a Chromium-family browser to drive for login
// (Helium, Chromium, Brave, Chrome, Edge, Vivaldi, Arc), or an error naming what
// to install. Any Chromium browser speaks the DevTools protocol; WebKit (Safari)
// does not, so a Safari-only user sets credentials by hand instead.
//
// The ungoogled builds (Helium, then Chromium) are tried first so they are the
// preferred login browser over the branded ones; reorder the lists below to
// change the preference.
func FindChromium() (string, error) {
	if runtime.GOOS == "darwin" {
		for _, app := range []string{"Helium", "Chromium", "Brave Browser", "Google Chrome", "Microsoft Edge", "Vivaldi", "Arc"} {
			p := "/Applications/" + app + ".app/Contents/MacOS/" + app
			if _, err := os.Stat(p); err == nil {
				return p, nil
			}
		}
	} else {
		for _, name := range []string{"helium", "chromium", "chromium-browser", "brave-browser", "brave", "google-chrome", "google-chrome-stable", "microsoft-edge", "vivaldi-stable"} {
			if p, err := exec.LookPath(name); err == nil {
				return p, nil
			}
		}
	}
	return "", errors.New("no Chromium-family browser found (Helium, Chromium, Brave, Chrome, Edge, …); install one, or set credentials by hand in " + UserEnvPath())
}

// Session is the captured browser state a plugin reads its credentials from.
type Session struct {
	cookies []*network.Cookie
	ctx     context.Context
}

// Cookie returns the named cookie's value, optionally restricted to a cookie
// domain containing one of the given suffixes (x reads x.com with a twitter.com
// fallback).
func (s *Session) Cookie(name string, domains ...string) string {
	for _, c := range s.cookies {
		if c.Name != name {
			continue
		}
		if len(domains) == 0 {
			return c.Value
		}
		for _, d := range domains {
			if strings.Contains(c.Domain, d) {
				return c.Value
			}
		}
	}
	return ""
}

// CookieHeader joins every cookie whose domain contains suffix into a Cookie
// header value ("a=1; b=2"), for readers that authenticate with the whole
// session cookie.
func (s *Session) CookieHeader(suffix string) string {
	seen := map[string]bool{}
	var parts []string
	for _, c := range s.cookies {
		if !strings.Contains(c.Domain, suffix) || seen[c.Name] {
			continue
		}
		seen[c.Name] = true
		parts = append(parts, c.Name+"="+c.Value)
	}
	return strings.Join(parts, "; ")
}

// Eval runs a JS expression in the logged-in page and returns its string result
// (slack reads its workspace token out of localStorage this way).
func (s *Session) Eval(js string) (string, error) {
	var out string
	err := chromedp.Run(s.ctx, chromedp.Evaluate(js, &out))
	return out, err
}

// Login is how one service is signed in to: the page to open, and what to keep
// of the session once it is.
type Login struct {
	URL     string
	Capture func(*Session) (map[string]string, error)
}

// OpenLogin starts the login browser on a blank page, under a dedicated
// persistent profile (so re-login is rare, and it never drives your real
// profile, which modern Chromium blocks CDP from anyway). shut lets the browser
// write its cookies out before it goes, and is safe to call twice.
func OpenLogin(ctx context.Context) (browser context.Context, shut func(), err error) {
	path, err := FindChromium()
	if err != nil {
		return nil, nil, err
	}
	profile := loginProfile()
	if err := os.MkdirAll(profile, 0o700); err != nil {
		return nil, nil, err
	}
	if loginBrowserPID() != 0 {
		return nil, nil, errors.New("the login browser is already open on this machine; close it first")
	}

	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.ExecPath(path),
		chromedp.UserDataDir(profile),
		chromedp.Flag("headless", false),
		// Hide automation from bot detection: Google OAuth refuses sign-in
		// ("This browser or app may not be secure") and X rate-limits login
		// when navigator.webdriver is true.
		chromedp.Flag("enable-automation", false),
		chromedp.Flag("disable-blink-features", "AutomationControlled"),
		// Keep extensions the user installed into this profile, e.g. a password
		// manager holding the passkey for an account with no password.
		chromedp.Flag("disable-extensions", false),
	)
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(ctx, opts...)
	browserCtx, _ := chromedp.NewContext(allocCtx)
	shut = sync.OnceFunc(func() {
		done := make(chan struct{})
		go func() {
			_ = chromedp.Cancel(browserCtx)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		cancelAlloc()
	})
	if err := chromedp.Run(browserCtx); err != nil {
		shut()
		return nil, nil, fmt.Errorf("open browser: %w", err)
	}
	return browserCtx, shut, nil
}

// loginProfile is always local, never under TUI_SYNC_DIR: a live Chromium
// profile does not survive file syncing, and the captured values land in
// UserEnvPath anyway.
func loginProfile() string { return filepath.Join(userConfigDir(), "tui", "profile") }

// loginBrowserPID is the running browser that holds the login profile, or 0. A
// second one started on it hands over to the first and exits, which reads as a
// crash.
func loginBrowserPID() int {
	// a symlink to "<host>-<pid>", left behind by a browser that was killed
	held, err := os.Readlink(filepath.Join(loginProfile(), "SingletonLock"))
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(held[strings.LastIndexByte(held, '-')+1:])
	if err != nil {
		return 0
	}
	// The pid may be someone else's by now; only the browser names the profile.
	out, _ := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if !strings.Contains(string(out), "--user-data-dir="+loginProfile()) {
		return 0
	}
	return pid
}

// CloseLoginBrowser asks a login browser left open to quit, and waits for it: a
// server that was killed leaves one behind, and from the web UI there is no
// other way to get at it.
func CloseLoginBrowser() {
	pid := loginBrowserPID()
	if pid == 0 {
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Signal(syscall.SIGTERM)
	}
	for range 50 {
		if loginBrowserPID() == 0 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Read takes what the login keeps out of a browser OpenLogin started.
func (l Login) Read(browser context.Context) (map[string]string, error) {
	var cookies []*network.Cookie
	if err := chromedp.Run(browser, chromedp.ActionFunc(func(ctx context.Context) error {
		c, err := storage.GetCookies().Do(ctx)
		cookies = c
		return err
	})); err != nil {
		return nil, fmt.Errorf("read cookies: %w", err)
	}
	vars, err := l.Capture(&Session{cookies: cookies, ctx: browser})
	if err != nil {
		return nil, err
	}
	if len(vars) == 0 {
		return nil, errors.New("nothing captured; were you fully logged in?")
	}
	return vars, nil
}

// RunAuth drives a browser login from the terminal and saves the captured
// credentials: it opens the login page, waits for you to sign in and press
// Enter, then upserts what the login captures into UserEnvPath.
func RunAuth(ctx context.Context, l Login) error {
	browser, shut, err := OpenLogin(ctx)
	if err != nil {
		return err
	}
	defer shut()

	fmt.Printf("Opening %s…\n", l.URL)
	if err := chromedp.Run(browser, chromedp.Navigate(l.URL)); err != nil {
		return fmt.Errorf("open browser: %w", err)
	}

	fmt.Println("\n  1. Log in to the site in the browser window that just opened.")
	fmt.Println("  2. Reach the logged-in page.")
	fmt.Println("  3. Come back here and press Enter to capture the session.")
	// The read can't be interrupted, and the plugins catch SIGINT to cancel ctx,
	// so a bare read here would leave Ctrl-C doing nothing.
	enter := make(chan struct{})
	go func() {
		bufio.NewReader(os.Stdin).ReadString('\n')
		close(enter)
	}()
	select {
	case <-enter:
	case <-ctx.Done():
		return errors.New("login cancelled")
	}

	vars, err := l.Read(browser)
	if err != nil {
		return err
	}
	if err := UpsertUserEnv(vars); err != nil {
		return err
	}
	fmt.Printf("\nSaved %d value(s) to %s.\n", len(vars), UserEnvPath())
	return nil
}
