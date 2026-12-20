package ordermanager

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"

	"github.com/kdraigo/dev_sdk/orderplan"
)

// event is one server-sent event of the executor stream.
type event struct {
	Name string
	Data string
}

// decision is a "decided" event, and each entry of "ready".
type decision struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Hash   string `json:"hash"`
}

// readEvents reads server-sent events until the stream ends: "event:" and
// "data:" lines, a blank line closing each; ":" lines are keep-alives.
func readEvents(r io.Reader, on func(event)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	var ev event
	var data []string
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if ev.Name != "" || len(data) > 0 {
				ev.Data = strings.Join(data, "\n")
				on(ev)
			}
			ev, data = event{}, nil
		case strings.HasPrefix(line, ":"):
		case strings.HasPrefix(line, "event:"):
			ev.Name = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	return sc.Err()
}

// decisions is what an event asks the executor to act on: the confirmed
// proposals in "ready", or a "decided" one.
func decisions(ev event) []decision {
	switch ev.Name {
	case "ready":
		var r struct {
			Confirmed []decision `json:"confirmed"`
		}
		if json.Unmarshal([]byte(ev.Data), &r) == nil {
			return r.Confirmed
		}
	case "decided":
		var d decision
		if json.Unmarshal([]byte(ev.Data), &d) == nil && d.ID != "" {
			return []decision{d}
		}
	}
	return nil
}

// BuildRequest is a "build" event: research_service asks the order manager to
// build the ticket of a plan the AI proposed from one of the user's drawings
// (POST /orders/plans), on this account's numbers and limits, and propose it.
type BuildRequest struct {
	Request string      `json:"request"`
	Plan    PlanRequest `json:"plan"`
	// Action, when set, is an action on what is open instead of a plan:
	// close, cancel, move_stop, move_target or rules.
	Action *ActionRequest `json:"action,omitempty"`
	// Origin is where the request came from (Origin*); empty from a
	// research_service older than origins, which is local.
	Origin string `json:"origin,omitempty"`
}

// ActionRequest is an action the AI asked for through kdraigo.
type ActionRequest struct {
	Kind    string  `json:"kind"`
	Venue   string  `json:"venue"`
	Pair    string  `json:"pair"`
	OrderID string  `json:"order_id,omitempty"`
	Stop    float64 `json:"stop,omitempty"`
	Target  float64 `json:"target,omitempty"`
	// rules: the new set (all of it).
	StopRules  []orderplan.StopRule  `json:"stop_rules,omitempty"`
	Trail      *orderplan.Trail      `json:"trail,omitempty"`
	Conditions []orderplan.Condition `json:"conditions,omitempty"`
}

// PlanRequest is the drawing's plan as research_service read it, and how the
// user chose to enter.
type PlanRequest struct {
	Venue          string              `json:"venue"`
	Pair           string              `json:"pair"`
	DrawingID      string              `json:"drawing_id"`
	DrawingVersion int64               `json:"drawing_version"`
	Side           orderplan.Side      `json:"side"`
	EntryType      orderplan.EntryType `json:"entry_type"`
	Entry          float64             `json:"entry"`
	Stop           float64             `json:"stop"`
	Target         float64             `json:"target"`
	Risk           float64             `json:"risk,omitempty"`
	// Targets, two or more, take the position off in parts (the last is
	// the drawing's target); StopToEntry moves the stop to the entry after
	// the first.
	Targets     []orderplan.TargetLeg `json:"targets,omitempty"`
	StopToEntry bool                  `json:"stop_to_entry,omitempty"`
	// Conditions cancel the resting entry or close the position on a bar's
	// close, or cancel the entry at a time.
	Conditions []orderplan.Condition `json:"conditions,omitempty"`
	// StopRules move the stop on events (Milestone 3a).
	StopRules []orderplan.StopRule `json:"stop_rules,omitempty"`
	// Trail moves the stop after each closed bar once it started (3b).
	Trail *orderplan.Trail `json:"trail,omitempty"`
	// Replaces is a resting or armed entry on the same contract that this
	// order takes the place of (F3): its exchange order id, or armed:<plan>.
	Replaces string `json:"replaces,omitempty"`
}

// builds is what an event asks the order manager to build: a "build" event,
// or the ones still waiting in "ready".
func builds(ev event) []BuildRequest {
	switch ev.Name {
	case "ready":
		var r struct {
			Builds []BuildRequest `json:"builds"`
		}
		if json.Unmarshal([]byte(ev.Data), &r) == nil {
			return r.Builds
		}
	case "build":
		var b BuildRequest
		if json.Unmarshal([]byte(ev.Data), &b) == nil && b.Request != "" {
			return []BuildRequest{b}
		}
	}
	return nil
}
