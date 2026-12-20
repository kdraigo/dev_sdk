package ordermanager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/signing"
)

// Proposal is research_service's order proposal.
type Proposal struct {
	ID string `json:"id"`
	// Kind is open (Ticket is an orderplan.Ticket) or an action on what is
	// open: close, cancel, move_stop (Ticket is an orderplan.Action).
	Kind           string          `json:"kind"`
	Venue          string          `json:"venue"`
	Pair           string          `json:"pair"`
	DrawingID      string          `json:"drawing_id"`
	DrawingVersion int64           `json:"drawing_version"`
	Side           string          `json:"side"`
	EntryType      string          `json:"entry_type"`
	Ticket         json.RawMessage `json:"ticket"`
	Hash           string          `json:"hash"`
	Status         string          `json:"status"`
	Mode           string          `json:"mode"`
	Executor       string          `json:"executor"`
	CreatedAt      time.Time       `json:"created_at"`
	ExpiresAt      time.Time       `json:"expires_at"`
	DecidedAt      *time.Time      `json:"decided_at,omitempty"`
	DecidedVia     *string         `json:"decided_via,omitempty"`
	Result         json.RawMessage `json:"result,omitempty"`
	FinishedAt     *time.Time      `json:"finished_at,omitempty"`
	// PaperAccount and PaperName: an order on a paper wallet, which
	// kdraigo places itself (no executor); nil for the exchange account.
	PaperAccount *string `json:"paper_account,omitempty"`
	PaperName    *string `json:"paper_name,omitempty"`
	// Origin is where the proposal came from (Origin*), OriginApp the
	// connected app's own name for itself (display only).
	Origin    string  `json:"origin,omitempty"`
	OriginApp *string `json:"origin_app,omitempty"`
}

// IsAction: a close, cancel, move_stop or move_target.
func (p *Proposal) IsAction() bool {
	switch p.Kind {
	case KindClose, KindCancel, KindMoveStop, KindMoveTarget, KindRules:
		return true
	}
	return false
}

// OpenTicket is an open's ticket.
func (p *Proposal) OpenTicket() (orderplan.Ticket, error) {
	var t orderplan.Ticket
	if p.IsAction() {
		return t, fmt.Errorf("proposal %s is a %s, not an open", p.ID, p.Kind)
	}
	return t, json.Unmarshal(p.Ticket, &t)
}

// Action is an action's.
func (p *Proposal) Action() (orderplan.Action, error) {
	var a orderplan.Action
	if !p.IsAction() {
		return a, fmt.Errorf("proposal %s is an open, not an action", p.ID)
	}
	return a, json.Unmarshal(p.Ticket, &a)
}

// Proposal kinds (research_service db.Kind*).
const (
	KindOpen       = "open"
	KindClose      = "close"
	KindCancel     = "cancel"
	KindMoveStop   = "move_stop"
	KindMoveTarget = "move_target"
	// KindRules replaces a followed order's stop rules, trail and conditions.
	KindRules = "rules"
)

// Proposal states (research_service db.Proposal*).
const (
	StatusPending   = "pending"
	StatusConfirmed = "confirmed"
	StatusPlaced    = "placed"
	StatusFailed    = "failed"
)

// ProposalInput is POST /orders/proposals: an open from a drawing (Ticket),
// or an action (Kind and Action).
type ProposalInput struct {
	Venue          string            `json:"venue"`
	Pair           string            `json:"pair"`
	DrawingID      string            `json:"drawing_id,omitempty"`
	DrawingVersion int64             `json:"drawing_version,omitempty"`
	Ticket         *orderplan.Ticket `json:"ticket,omitempty"`
	Kind           string            `json:"kind,omitempty"`
	Action         *orderplan.Action `json:"action,omitempty"`
	Executor       string            `json:"executor"`
	AutoAllowed    bool              `json:"auto_allowed"`
	// Request is the build request this proposal answers (an order
	// manager's), empty when the executor proposed it itself.
	Request string `json:"request,omitempty"`
}

// Drawing is a stored chart drawing with its version.
type Drawing struct {
	ID      string          `json:"id"`
	Author  string          `json:"author"`
	Body    json.RawMessage `json:"body"`
	Version int64           `json:"version"`
}

// Server is what the executor asks kdraigo: an interface, so tests use a fake.
type Server interface {
	ChartMarket(ctx context.Context) (venue, pair string, err error)
	Drawings(ctx context.Context, venue, pair string) ([]Drawing, error)
	Propose(ctx context.Context, in ProposalInput) (*Proposal, error)
	Proposal(ctx context.Context, id string) (*Proposal, error)
	Proposals(ctx context.Context, limit int) ([]Proposal, error)
	Withdraw(ctx context.Context, id string) (*Proposal, error)
	Report(ctx context.Context, id, executor, status string, result any) (*Proposal, error)
	Events(ctx context.Context, executor string) (io.ReadCloser, error)
	// RequestResult answers a request from the stream (build): proposed,
	// refused or failed, with what explains it.
	RequestResult(ctx context.Context, id, executor, status string, result any) error
	// ReportState sends an order manager's state for the Chart page.
	ReportState(ctx context.Context, executor string, s ManagerState) error
}

// HTTPServer is Server over requests to research_service, signed with the
// user's kdraigo API key (signing version 2).
type HTTPServer struct {
	// Endpoint is the platform's address, https://kdraigo.com: the gateway
	// sends /research to research_service.
	Endpoint string
	// KeyID and PrivateKey (hex Ed25519) are the user's kdraigo API key.
	KeyID      string
	PrivateKey string
	// Client sends requests (nil: one with no timeout, which the stream
	// needs; requests end with their ctx).
	Client *http.Client
	// Kind is the executor's kind on its stream: KindManager for an order
	// manager, which kdraigo then asks to build the AI's plans; empty for the
	// executor inside kdraigo-mcp.
	Kind string
}

// KindManager is an order manager's stream kind (research_service
// ExecutorKindManager).
const KindManager = "order_manager"

const (
	api      = "/api/v1/dev"
	research = "/research"
)

// request is a signed request to research_service. The signature covers the
// path research_service receives, after the gateway strips /research.
func (s HTTPServer) request(ctx context.Context, method, path string, q url.Values, body []byte) (*http.Request, error) {
	full := strings.TrimRight(s.Endpoint, "/") + research + path
	if len(q) > 0 {
		full += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, full, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	// The platform verifies over the decoded path (lib/auth: r.URL.Path), so
	// an escaped id is signed as it arrives.
	signed := path
	if p, err := url.PathUnescape(path); err == nil {
		signed = p
	}
	h, err := signing.Headers(signing.StyleStandard, s.KeyID, s.PrivateKey, method, signed, q, body)
	if err != nil {
		return nil, fmt.Errorf("signing: %w", err)
	}
	for k, vs := range h {
		req.Header[k] = vs
	}
	return req, nil
}

func (s HTTPServer) client() *http.Client {
	if s.Client != nil {
		return s.Client
	}
	return http.DefaultClient
}

// apiError reads a refusal's words from its body.
func apiError(status int, raw []byte) *APIError {
	var e struct {
		Error string `json:"error"`
	}
	msg := strings.TrimSpace(string(raw))
	if json.Unmarshal(raw, &e) == nil && e.Error != "" {
		msg = e.Error
	}
	return &APIError{Status: status, Message: msg}
}

// APIError is a refusal from kdraigo, with its status and words.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return e.Message }

func (s HTTPServer) do(ctx context.Context, method, path string, q url.Values, body, out any) error {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return fmt.Errorf("%s %s: encode: %w", method, path, err)
		}
	}
	req, err := s.request(ctx, method, api+path, q, raw)
	if err != nil {
		return err
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return fmt.Errorf("http: %w", err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return fmt.Errorf("%s %s: read: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return apiError(resp.StatusCode, got)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(got, out); err != nil {
		return fmt.Errorf("%s %s: decode: %w", method, path, err)
	}
	return nil
}

// ChartMarket is the market of the user's shared chart now.
func (s HTTPServer) ChartMarket(ctx context.Context) (string, string, error) {
	var r struct {
		Reason string `json:"reason"`
		View   *struct {
			Venue string `json:"venue"`
			Pair  string `json:"pair"`
		} `json:"view"`
	}
	if err := s.do(ctx, http.MethodGet, "/chart/view", nil, nil, &r); err != nil {
		return "", "", err
	}
	if r.View == nil {
		reason := r.Reason
		if reason == "" {
			reason = "there is no shared chart"
		}
		return "", "", fmt.Errorf("no chart to read: %s", reason)
	}
	return r.View.Venue, r.View.Pair, nil
}

func (s HTTPServer) Drawings(ctx context.Context, venue, pair string) ([]Drawing, error) {
	var r struct {
		Drawings []Drawing `json:"drawings"`
	}
	err := s.do(ctx, http.MethodGet, "/charts/"+url.PathEscape(venue)+"/"+url.PathEscape(pair)+"/drawings", nil, nil, &r)
	return r.Drawings, err
}

func (s HTTPServer) Propose(ctx context.Context, in ProposalInput) (*Proposal, error) {
	var p Proposal
	return &p, s.do(ctx, http.MethodPost, "/orders/proposals", nil, in, &p)
}

func (s HTTPServer) Proposal(ctx context.Context, id string) (*Proposal, error) {
	var p Proposal
	return &p, s.do(ctx, http.MethodGet, "/orders/proposals/"+url.PathEscape(id), nil, nil, &p)
}

func (s HTTPServer) Proposals(ctx context.Context, limit int) ([]Proposal, error) {
	var r struct {
		Proposals []Proposal `json:"proposals"`
	}
	err := s.do(ctx, http.MethodGet, "/orders/proposals", url.Values{"limit": {strconv.Itoa(limit)}}, nil, &r)
	return r.Proposals, err
}

func (s HTTPServer) Withdraw(ctx context.Context, id string) (*Proposal, error) {
	var p Proposal
	return &p, s.do(ctx, http.MethodPost, "/orders/proposals/"+url.PathEscape(id)+"/reject", nil, struct{}{}, &p)
}

func (s HTTPServer) Report(ctx context.Context, id, executor, status string, result any) (*Proposal, error) {
	var p Proposal
	body := map[string]any{"executor": executor, "status": status, "result": result}
	return &p, s.do(ctx, http.MethodPost, "/orders/proposals/"+url.PathEscape(id)+"/result", nil, body, &p)
}

// CapChecksOrigin is what an order manager declares on its stream: it checks
// where each proposal came from against accept_proposals_from, so kdraigo may
// send it a browser AI's plan. In the signed query, so it cannot be added on
// the way.
const CapChecksOrigin = "checks_origin"

// CapReplaces: the order manager builds an order that replaces a resting or
// armed entry (PlanRequest.Replaces), so kdraigo may send it one.
const CapReplaces = "replaces"

func (s HTTPServer) Events(ctx context.Context, executor string) (io.ReadCloser, error) {
	q := url.Values{"executor": {executor}}
	if s.Kind != "" {
		q.Set("kind", s.Kind)
	}
	if s.Kind == KindManager {
		q.Set("caps", CapChecksOrigin+","+CapReplaces)
	}
	req, err := s.request(ctx, http.MethodGet, api+"/orders/executor/events", q, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := s.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("http: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, apiError(resp.StatusCode, raw)
	}
	return resp.Body, nil
}

// RequestResult is POST /orders/requests/{id}/result.
func (s HTTPServer) RequestResult(ctx context.Context, id, executor, status string, result any) error {
	return s.do(ctx, http.MethodPost, "/orders/requests/"+url.PathEscape(id)+"/result", nil,
		map[string]any{"executor": executor, "status": status, "result": result}, nil)
}

// ReportState is POST /orders/managers/{id}/state.
func (s HTTPServer) ReportState(ctx context.Context, executor string, st ManagerState) error {
	return s.do(ctx, http.MethodPost, "/orders/managers/"+url.PathEscape(executor)+"/state", nil, st, nil)
}
