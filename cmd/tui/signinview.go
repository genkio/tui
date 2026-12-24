package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	cdppage "github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/genkio/tui/core"
)

// signinFrame is the login browser as it looks now. W and H are the page's own
// pixels, which is what a tap is measured in; the picture is drawn finer.
type signinFrame struct {
	JPEG []byte
	W, H float64
	Host string
}

// signinEvent is one thing done to the picture.
type signinEvent struct {
	Kind string  `json:"t"` // down, move, up, wheel, text, key
	X    float64 `json:"x"`
	Y    float64 `json:"y"`
	DX   float64 `json:"dx"`
	DY   float64 `json:"dy"`
	Text string  `json:"text"` // what was typed, or the key's name
}

// signinView is a login browser somebody else is looking at. An interface so
// the session around it can be tested without opening one.
type signinView interface {
	send(ev signinEvent) error
	read(l core.Login) (map[string]string, error)
	close()
}

type signinTab struct {
	id     target.ID
	ctx    context.Context
	cancel context.CancelFunc
	host   string
}

// loginView shows the newest tab: a "sign in with Google" opens one of its own,
// and closes it to hand back to the first.
type loginView struct {
	w, h int64
	on   func(signinFrame)
	shut func()

	mu   sync.Mutex
	tabs []*signinTab
}

func openLoginView(ctx context.Context, loginURL string, w, h int, on func(signinFrame)) (signinView, error) {
	core.CloseLoginBrowser()
	// Not tied to ctx, whose end would kill the browser before it has written
	// its cookies down: close is what ends it.
	browser, shut, err := core.OpenLogin(context.WithoutCancel(ctx))
	if err != nil {
		return nil, err
	}
	v := &loginView{w: int64(w), h: int64(h), on: on, shut: shut}
	main := &signinTab{id: chromedp.FromContext(browser).Target.TargetID, ctx: browser, cancel: func() {}}
	chromedp.ListenBrowser(browser, func(ev any) {
		switch ev := ev.(type) {
		case *target.EventTargetCreated:
			t := ev.TargetInfo
			if t.Type != "page" || t.TargetID == main.id || strings.HasPrefix(t.URL, "chrome") || strings.HasPrefix(t.URL, "devtools") {
				return
			}
			go func() {
				tctx, cancel := chromedp.NewContext(browser, chromedp.WithTargetID(t.TargetID))
				if err := v.show(&signinTab{id: t.TargetID, ctx: tctx, cancel: cancel}); err != nil {
					cancel()
				}
			}()
		case *target.EventTargetDestroyed:
			go v.drop(ev.TargetID)
		}
	})
	if err := v.show(main); err != nil {
		v.close()
		return nil, err
	}
	// Not chromedp.Navigate, which waits for a load event a busy page can hold
	// back for a minute.
	if err := main.run(20*time.Second, chromedp.ActionFunc(func(ctx context.Context) error {
		_, _, _, _, err := cdppage.Navigate(loginURL).Do(ctx)
		return err
	})); err != nil {
		v.close()
		return nil, err
	}
	return v, nil
}

func (t *signinTab) run(limit time.Duration, actions ...chromedp.Action) error {
	ctx, cancel := context.WithTimeout(t.ctx, limit)
	defer cancel()
	return chromedp.Run(ctx, actions...)
}

func (v *loginView) top() *signinTab {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.tabs) == 0 {
		return nil
	}
	return v.tabs[len(v.tabs)-1]
}

func (v *loginView) show(t *signinTab) error {
	chromedp.ListenTarget(t.ctx, func(ev any) {
		// Off the listener: it runs on the loop the replies arrive through.
		switch ev := ev.(type) {
		case *cdppage.EventScreencastFrame:
			if v.top() == t {
				v.mu.Lock()
				host := t.host
				v.mu.Unlock()
				if jpg, err := base64.StdEncoding.DecodeString(ev.Data); err == nil {
					v.on(signinFrame{JPEG: jpg, W: ev.Metadata.DeviceWidth, H: ev.Metadata.DeviceHeight, Host: host})
				}
			}
			go func() { _ = t.run(10*time.Second, cdppage.ScreencastFrameAck(ev.SessionID)) }()
		case *cdppage.EventFrameNavigated:
			if ev.Frame.ParentID == "" {
				if u, err := url.Parse(ev.Frame.URL); err == nil {
					v.mu.Lock()
					t.host = u.Host
					v.mu.Unlock()
				}
			}
		case *cdppage.EventJavascriptDialogOpening:
			go func() { _ = t.run(10*time.Second, cdppage.HandleJavaScriptDialog(true)) }()
		}
	})
	// The first run on a tab's own context is what attaches to it, and a
	// timeout there would take the tab down with it.
	if err := chromedp.Run(t.ctx); err != nil {
		return err
	}
	// A popup may have got where it was going before we were listening.
	var host string
	_ = t.run(5*time.Second, chromedp.Evaluate("location.host", &host))
	v.mu.Lock()
	t.host = cmp.Or(t.host, host)
	v.tabs = append(v.tabs, t)
	v.mu.Unlock()
	return v.cast(t)
}

func (v *loginView) cast(t *signinTab) error {
	return t.run(20*time.Second,
		emulation.SetDeviceMetricsOverride(v.w, v.h, 2, false),
		cdppage.BringToFront(),
		cdppage.StartScreencast().WithFormat("jpeg").WithQuality(60),
	)
}

func (v *loginView) drop(id target.ID) {
	v.mu.Lock()
	i := slices.IndexFunc(v.tabs, func(t *signinTab) bool { return t.id == id })
	if i < 0 {
		v.mu.Unlock()
		return
	}
	gone := v.tabs[i]
	wasTop := i == len(v.tabs)-1
	v.tabs = slices.Delete(v.tabs, i, i+1)
	v.mu.Unlock()
	gone.cancel()
	if t := v.top(); wasTop && t != nil {
		_ = t.run(5*time.Second, cdppage.StopScreencast())
		_ = v.cast(t)
	}
}

var signinKeys = map[string]string{"Enter": kb.Enter, "Backspace": kb.Backspace, "Tab": kb.Tab, "Escape": kb.Escape}

func (v *loginView) send(ev signinEvent) error {
	t := v.top()
	if t == nil {
		return errors.New("the login window is gone")
	}
	mouse := func(kind input.MouseType) *input.DispatchMouseEventParams {
		return input.DispatchMouseEvent(kind, ev.X, ev.Y)
	}
	var act chromedp.Action
	switch ev.Kind {
	case "down":
		act = mouse(input.MousePressed).WithButton(input.Left).WithButtons(1).WithClickCount(1)
	case "move":
		act = mouse(input.MouseMoved).WithButton(input.Left).WithButtons(1)
	case "up":
		act = mouse(input.MouseReleased).WithButton(input.Left).WithClickCount(1)
	case "wheel":
		act = mouse(input.MouseWheel).WithDeltaX(ev.DX).WithDeltaY(ev.DY)
	case "text":
		// One character goes as a key press, which some forms wait for; a paste
		// or a word from an input method has no keys to press.
		if len(ev.Text) == 1 {
			act = chromedp.KeyEvent(ev.Text)
		} else {
			act = input.InsertText(ev.Text)
		}
	case "key":
		switch key := signinKeys[ev.Text]; {
		case key != "":
			act = chromedp.KeyEvent(key)
		case ev.Text == "Back":
			act = chromedp.Evaluate("history.back()", nil)
		case ev.Text == "Reload":
			act = cdppage.Reload()
		}
	}
	if act == nil {
		return errors.New("not something that can be done to a page")
	}
	return t.run(10*time.Second, act)
}

func (v *loginView) read(l core.Login) (map[string]string, error) {
	v.mu.Lock()
	var first *signinTab
	if len(v.tabs) > 0 {
		first = v.tabs[0]
	}
	v.mu.Unlock()
	if first == nil {
		return nil, errors.New("the login window is gone")
	}
	return l.Read(first.ctx)
}

func (v *loginView) close() { v.shut() }
