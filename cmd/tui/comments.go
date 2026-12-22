package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genkio/tui/core"
)

// Reddit refuses this session every listing of a subreddit's comments, and
// every bulk lookup of comment counts. A single thread still answers, so new
// comments are found by opening the subreddit's recent threads again.
const (
	threadsPerSweep = 8
	threadGap       = 2 * time.Second
	threadsBudget   = 5 * time.Minute
	// On a quiet subreddit a post's only comment can arrive five days after it.
	threadWindow = 7 * 24 * time.Hour
	// The newest this many of a thread's comments, per visit.
	threadComments = 100
	// How long a refusal keeps us away. The session being refused is also the
	// one the home timeline is read with.
	refusedRest = 2 * time.Hour

	commentPrefix = "t1_"
)

// recheckAfter is how long a thread is left alone, by the age of its post.
func recheckAfter(age time.Duration) time.Duration {
	if age < 48*time.Hour {
		return time.Hour
	}
	return 6 * time.Hour
}

// commentState is what is stored: the subreddits whose comments are wanted, and
// when each of their threads was last opened, so a restart does not open them
// all again.
type commentState struct {
	Subs    []string             `json:"subs"`
	Checked map[string]time.Time `json:"checked,omitempty"`
}

type commentStore struct {
	mu    sync.Mutex
	db    *feedDB
	state commentState
	rest  time.Time

	fetch func(ctx context.Context, post core.Item) ([]core.Item, error)
	gap   time.Duration
}

func loadCommentsDB(db *feedDB) (*commentStore, error) {
	st, err := db.loadComments()
	if err != nil {
		return nil, err
	}
	return &commentStore{db: db, state: st, fetch: fetchComments, gap: threadGap}, nil
}

func (s *commentStore) subs() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.state.Subs)
}

func (s *commentStore) set(sub string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	next.Subs = slices.DeleteFunc(slices.Clone(s.state.Subs), func(have string) bool { return have == sub })
	if on {
		next.Subs = append(next.Subs, sub)
	}
	return s.store(next)
}

// store is called with the lock held.
func (s *commentStore) store(next commentState) error {
	if s.db != nil {
		if err := s.db.saveComments(next); err != nil {
			return err
		}
	}
	s.state = next
	return nil
}

// due is the threads to open now: never opened first, then longest ago.
func (s *commentStore) due(posts []core.Item, now time.Time) []core.Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Before(s.rest) {
		return nil
	}
	var out []core.Item
	for _, p := range posts {
		if now.Sub(s.state.Checked[p.ID]) >= recheckAfter(now.Sub(p.At)) {
			out = append(out, p)
		}
	}
	slices.SortStableFunc(out, func(a, b core.Item) int {
		return cmp.Or(s.state.Checked[a.ID].Compare(s.state.Checked[b.ID]), b.At.Compare(a.At))
	})
	return out[:min(len(out), threadsPerSweep)]
}

func (s *commentStore) opened(ids []string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	next.Checked = map[string]time.Time{}
	for id, at := range s.state.Checked {
		if now.Sub(at) < threadWindow {
			next.Checked[id] = at
		}
	}
	for _, id := range ids {
		next.Checked[id] = now.UTC().Truncate(time.Second)
	}
	return s.store(next)
}

func (s *commentStore) refused(now time.Time) {
	s.mu.Lock()
	s.rest = now.Add(refusedRest)
	s.mu.Unlock()
}

// threads is every recent post of these subreddits, read and skipped ones too:
// being done with a post says nothing about what is said under it later.
func (c *feedCache) threads(subs []string, now time.Time) []core.Item {
	if len(subs) == 0 {
		return nil
	}
	return c.pick(now, func(e *feedEntry) bool {
		if e.App != "reddit" || !slices.Contains(subs, subKey(e.App, e.Source)) {
			return false
		}
		it := e.Wire.Item(now)
		_, post := redditRefOf(it)
		return post && !it.At.IsZero() && now.Sub(it.At) < threadWindow
	})
}

// sweepComments opens the threads that are due and files what was said in them.
func (s *sweeper) sweepComments(ctx context.Context) {
	if s.comments == nil {
		return
	}
	now := time.Now()
	due := s.comments.due(s.cache.threads(s.comments.subs(), now), now)
	if len(due) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, threadsBudget)
	defer cancel()

	var items []core.Item
	var opened []string
	for i, post := range due {
		if i > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(s.comments.gap):
			}
		}
		got, err := s.comments.fetch(ctx, post)
		if err != nil {
			logf("reddit comments: %s: %v", post.ID, err)
			var status redditStatus
			if errors.As(err, &status) && status.refusal() {
				s.comments.refused(now)
				// It may be this one thread that is closed to us, and left
				// unopened it would be first in line again after the rest.
				opened = append(opened, post.ID)
				break
			}
			var network *url.Error
			if errors.As(err, &network) || ctx.Err() != nil {
				break // the rest would fail too
			}
		}
		items = append(items, got...)
		opened = append(opened, post.ID)
	}
	kept, _ := s.screen(items, now)
	s.cache.upsert(s.measure(ctx, kept), now)
	if err := s.cache.save(); err != nil {
		logf("reddit comments: save cache: %v", err)
		return
	}
	if err := s.comments.opened(opened, now); err != nil {
		logf("reddit comments: %v", err)
	}
}

func fetchComments(ctx context.Context, post core.Item) ([]core.Item, error) {
	ctx, cancel := context.WithTimeout(ctx, threadTimeout)
	defer cancel()
	raw, err := getReddit(ctx, redditItemAPIs[0]+post.ID+".json?raw_json=1&sort=new&limit="+strconv.Itoa(threadComments))
	if err != nil {
		return nil, err
	}
	return commentsOf(post, raw)
}

func commentsOf(post core.Item, raw []byte) ([]core.Item, error) {
	var page []redditListing
	if err := json.Unmarshal(raw, &page); err != nil {
		return nil, fmt.Errorf("reddit answered with something unreadable: %w", err)
	}
	if len(page) < 2 {
		return nil, errors.New("reddit answered with no discussion at all")
	}
	var out []core.Item
	var walk func([]redditChild)
	walk = func(in []redditChild) {
		for _, ch := range in {
			if ch.Kind != "t1" {
				continue
			}
			d := ch.Data
			if text := redditText(d.Body); text != "" && d.ID != "" && d.Author != "AutoModerator" {
				out = append(out, core.Item{
					App: "reddit",
					// Its fullname: a bare id could be some post's.
					ID:     commentPrefix + d.ID,
					Title:  "💬 " + post.Title,
					Body:   text,
					Source: post.Source,
					Author: strings.TrimSpace(d.Author),
					// context shows the comments it answers above it.
					URL: "https://old.reddit.com/comments/" + post.ID + "/_/" + d.ID + "/?context=3",
					At:  time.Unix(int64(d.CreatedUTC), 0).UTC(),
				})
			}
			walk(d.Replies.listing.Data.Children)
		}
	}
	walk(page[1].Data.Children)
	return out, nil
}

// commentSub is the subreddit a pick stands for, the one kind of chip whose
// comments can be fetched.
func commentSub(sel feedSel) (string, bool) {
	return sel.Sub, sel.Kind == "app" && sel.Key == "reddit" && sel.Sub != ""
}

// handleComments (POST /comments) starts or stops fetching one subreddit's
// comments. Stopping leaves the ones already here.
func handleComments(w http.ResponseWriter, r *http.Request, comments *commentStore, sweep *sweeper) {
	on := r.FormValue("on")
	if on != "0" && on != "1" {
		http.Error(w, "on must be 0 or 1", http.StatusBadRequest)
		return
	}
	sub, ok := commentSub(parseSel(r.Form))
	if !ok {
		http.Error(w, "only a subreddit's comments can be fetched", http.StatusBadRequest)
		return
	}
	if err := comments.set(sub, on == "1"); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if on == "1" {
		sweep.kick()
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"ok":true,"comments":%t}`, on == "1")
}
