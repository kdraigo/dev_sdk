package ordermanager

import (
	"bufio"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"sync"
	"time"
)

// Journal is the executor's local record of what it started placing and
// what it reported, one JSON line each (~/.kdraigo/orders-journal.jsonl). It
// is what keeps a proposal from being placed twice: after a crash between
// placing and reporting, the next run finds "started" without "reported" and
// looks at the exchange instead of placing again.
type Journal struct {
	path string
	mu   sync.Mutex
	// state: proposal id → "started" or "reported".
	state map[string]string
	// built: proposal id → its origin, for each proposal this order manager
	// built itself; it places no confirmed proposal missing from here.
	built map[string]string
	// opens: when each open began placing.
	opens []time.Time
}

type journalLine struct {
	ID     string    `json:"id"`
	Event  string    `json:"event"`          // started, reported
	Kind   string    `json:"kind,omitempty"` // open, on a started open
	Hash   string    `json:"hash,omitempty"`
	Status string    `json:"status,omitempty"`
	Origin string    `json:"origin,omitempty"` // on built
	At     time.Time `json:"at"`
}

// OpenJournal reads the journal at path (none yet is an empty one).
func OpenJournal(path string) (*Journal, error) {
	j := &Journal{path: path, state: map[string]string{}, built: map[string]string{}}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return j, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l journalLine
		if json.Unmarshal(sc.Bytes(), &l) != nil || l.ID == "" {
			continue
		}
		if l.Event == "built" {
			j.built[l.ID] = l.Origin
			continue
		}
		if j.state[l.ID] != "reported" {
			j.state[l.ID] = l.Event
		}
		if l.Event == "started" && l.Kind == "open" {
			j.opens = append(j.opens, l.At)
		}
	}
	return j, sc.Err()
}

// State is "", "started" or "reported".
func (j *Journal) State(id string) string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.state[id]
}

// Started records, before anything reaches the exchange, that placing began.
func (j *Journal) Started(id, hash string) error {
	return j.write(journalLine{ID: id, Event: "started", Hash: hash, At: time.Now().UTC()})
}

// StartedOpen is Started for a new position, counted by OpensSince.
func (j *Journal) StartedOpen(id, hash string) error {
	return j.write(journalLine{ID: id, Event: "started", Kind: "open", Hash: hash, At: time.Now().UTC()})
}

// OpensSince is how many new positions began placing at or after t (a nil
// journal: none known).
func (j *Journal) OpensSince(t time.Time) int {
	if j == nil {
		return 0
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	n := 0
	for _, at := range j.opens {
		if !at.Before(t) {
			n++
		}
	}
	return n
}

// Reported records that kdraigo heard the outcome.
func (j *Journal) Reported(id, status string) error {
	return j.write(journalLine{ID: id, Event: "reported", Status: status, At: time.Now().UTC()})
}

// Built records a proposal this order manager built, and where it came
// from: it places a confirmed proposal only if it built it, for that origin.
func (j *Journal) Built(id, origin string) error {
	return j.write(journalLine{ID: id, Event: "built", Origin: normOrigin(origin), At: time.Now().UTC()})
}

// BuiltFrom is the origin a proposal was built for, and whether this order
// manager built it.
func (j *Journal) BuiltFrom(id string) (string, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	o, ok := j.built[id]
	return o, ok
}

// normOrigin: an empty origin (from an older research_service) is local.
func normOrigin(o string) string {
	if o == "" {
		return OriginLocal
	}
	return o
}

func (j *Journal) write(l journalLine) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(j.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if l.Event == "built" {
		j.built[l.ID] = l.Origin
		return nil
	}
	j.state[l.ID] = l.Event
	if l.Event == "started" && l.Kind == "open" {
		j.opens = append(j.opens, l.At)
	}
	return nil
}
