package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/genkio/tui/core"
)

// pin is one pinned chip: a whole source, or with Sub one stream of it, keyed
// the way the second row keys its chips (see subKey).
type pin struct {
	App string `json:"app"`
	Sub string `json:"sub,omitempty"`
}

// pinStore is the chips the reader pinned. What it catches is worked out on
// each read rather than stamped on the items, so a pin covers what is already
// waiting as well as what the next fetch brings.
type pinStore struct {
	mu   sync.Mutex
	db   *feedDB
	pins []pin
}

func loadPinsDB(db *feedDB) (*pinStore, error) {
	pins, err := db.loadPins()
	if err != nil {
		return nil, err
	}
	return &pinStore{db: db, pins: pins}, nil
}

func (s *pinStore) list() []pin {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.pins)
}

func (s *pinStore) set(p pin, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := slices.DeleteFunc(slices.Clone(s.pins), func(q pin) bool { return q == p })
	if on {
		next = append(next, p)
	}
	if s.db != nil {
		if err := s.db.savePins(next); err != nil {
			return err
		}
	}
	s.pins = next
	return nil
}

// pinOf is the pin a pick stands for. Only a source or one of its streams can
// be pinned: every other chip is a slice across sources.
func pinOf(sel feedSel) (pin, bool) {
	if sel.Kind != "app" {
		return pin{}, false
	}
	return pin{App: sel.Key, Sub: sel.Sub}, true
}

func pinnedBy(pins []pin, app, source string) bool {
	return slices.ContainsFunc(pins, func(p pin) bool {
		return p.App == app && (p.Sub == "" || p.Sub == subKey(app, source))
	})
}

// pinned is everything unread the pins catch, whatever the sift made of it:
// unlike unread, what it set aside is in here too, and stays in the skipped
// pile as well.
func (c *feedCache) pinned(now time.Time, pins []pin) []core.Item {
	return c.pick(now, func(e *feedEntry) bool {
		return !e.Read && !e.gisting() && pinnedBy(pins, e.App, e.Source)
	})
}

// handlePin (POST /pin) pins or unpins one chip.
func handlePin(w http.ResponseWriter, r *http.Request, pins *pinStore) {
	on := r.FormValue("on")
	if on != "0" && on != "1" {
		http.Error(w, "on must be 0 or 1", http.StatusBadRequest)
		return
	}
	p, ok := pinOf(parseSel(r.Form))
	if !ok {
		http.Error(w, "only a source or one of its streams can be pinned", http.StatusBadRequest)
		return
	}
	if err := pins.set(p, on == "1"); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"ok":true,"pinned":%t}`, on == "1")
}

func decodePins(text string) ([]pin, error) {
	if text == "" {
		return nil, nil
	}
	var pins []pin
	if err := json.Unmarshal([]byte(text), &pins); err != nil {
		return nil, fmt.Errorf("stored pins: %w", err)
	}
	return pins, nil
}
