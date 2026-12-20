package ordermanager

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kdraigo/dev_sdk/orderexec"
	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/kdraigo/dev_sdk/signing"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func buildLong(id string) BuildRequest {
	return BuildRequest{Request: id, Plan: PlanRequest{
		Venue: "bybit_futures", Pair: "BTCUSDT", DrawingID: "ai_1", DrawingVersion: 7,
		Side: orderplan.Long, EntryType: orderplan.AtMarket, Entry: 65000, Stop: 64000, Target: 67000,
	}}
}

// A plan research_service read from a drawing becomes a proposal built on
// this account's numbers, answering the request.
func TestHandleBuild_Proposes(t *testing.T) {
	e, srv, _ := rig(t)
	e.HandleBuild(context.Background(), buildLong("rq-1"))

	require.Len(t, srv.proposed, 1)
	in := srv.proposed[0]
	assert.Equal(t, "rq-1", in.Request)
	assert.Equal(t, "ai_1", in.DrawingID)
	assert.Equal(t, int64(7), in.DrawingVersion)
	assert.Equal(t, "pc-test0001", in.Executor)
	require.NotNil(t, in.Ticket)
	assert.True(t, in.Ticket.OK)
	assert.Equal(t, 0.01, in.Ticket.Qty, "10 USDT over a 1000 stop")

	assert.Equal(t, RequestProposed, srv.requests["rq-1"])
	assert.Equal(t, "p-1", srv.requestDocs["rq-1"].Proposal)
}

func TestHandleBuild_Refuses(t *testing.T) {
	e, srv, _ := rig(t)
	e.cfg.Limits.MinRewardToRisk = 3 // the plan pays 2R
	e.HandleBuild(context.Background(), buildLong("rq-1"))
	assert.Empty(t, srv.proposed, "nothing is proposed")
	assert.Equal(t, RequestRefused, srv.requests["rq-1"])
	doc := srv.requestDocs["rq-1"]
	require.NotNil(t, doc.Ticket)
	assert.Contains(t, doc.Error, "reward to risk")

	b := buildLong("rq-2")
	b.Plan.Venue = "binance_futures"
	e.HandleBuild(context.Background(), b)
	assert.Equal(t, RequestRefused, srv.requests["rq-2"])
	assert.Contains(t, srv.requestDocs["rq-2"].Error, "this order manager trades bybit_futures")

	b = buildLong("rq-3")
	b.Plan.EntryType = ""
	e.HandleBuild(context.Background(), b)
	assert.Equal(t, RequestRefused, srv.requests["rq-3"])
}

// MaxOrdersPerDay counts the positions this account opened today, from the
// journal, at the proposal and again at placing.
func TestMaxOrdersPerDay(t *testing.T) {
	e, srv, _ := rig(t)
	e.cfg.Limits.MaxOrdersPerDay = 1
	require.NoError(t, e.journal.StartedOpen("old-1", "h"))
	e.HandleBuild(context.Background(), buildLong("rq-1"))
	assert.Equal(t, RequestRefused, srv.requests["rq-1"])
	assert.Contains(t, srv.requestDocs["rq-1"].Error, "orders today")

	assert.Equal(t, 1, e.journal.OpensSince(time.Now().UTC().Truncate(24*time.Hour)))
	assert.Equal(t, 0, e.journal.OpensSince(time.Now().Add(time.Hour)))
	var none *Journal
	assert.Equal(t, 0, none.OpensSince(time.Time{}), "no journal knows none")

	reopened, err := OpenJournal(e.journal.path)
	require.NoError(t, err)
	assert.Equal(t, 1, reopened.OpensSince(time.Now().UTC().Truncate(24*time.Hour)), "kept across a restart")
}

func TestBuildsFromEvents(t *testing.T) {
	raw, _ := json.Marshal(buildLong("rq-1"))
	assert.Equal(t, []BuildRequest{buildLong("rq-1")}, builds(event{Name: "build", Data: string(raw)}))
	ready, _ := json.Marshal(map[string]any{"confirmed": []any{}, "builds": []BuildRequest{buildLong("rq-2")}})
	assert.Equal(t, []BuildRequest{buildLong("rq-2")}, builds(event{Name: "ready", Data: string(ready)}))
	assert.Empty(t, builds(event{Name: "build", Data: `{"plan":{}}`}), "a build without its request id is dropped")
	assert.Empty(t, builds(event{Name: "decided", Data: `{"id":"p-1"}`}))
}

func TestRequireStopDefaultsOn(t *testing.T) {
	c := testConfig()
	assert.True(t, c.StopRequired())
	off := false
	c.RequireStop = &off
	assert.False(t, c.StopRequired())
}

// HTTPServer signs each request over the path research_service receives
// (the gateway strips /research), with the user's kdraigo key.
func TestHTTPServerSigns(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	var got []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		path := strings.TrimPrefix(r.URL.Path, "/research")
		q := r.URL.Query()
		sig, _ := hex.DecodeString(r.Header.Get("X-Signature"))
		ok := ed25519.Verify(pub, []byte(signing.Canonical(r.Method, path, q, r.Header.Get("X-Timestamp"), r.Header.Get("X-Nonce"), body)), sig)
		if r.URL.Query().Get("executor") != "" {
			got = append(got, "query "+r.URL.RawQuery)
		}
		got = append(got, r.Method+" "+r.URL.Path+" key="+r.Header.Get("X-Key-ID")+" ok="+strconv.FormatBool(ok)+" accept="+r.Header.Get("Accept"))
		switch {
		case strings.HasSuffix(r.URL.Path, "/result"):
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/events"):
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: ready\ndata: {}\n\n")
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":"orders from your AI are part of Plus and Pro"}`)
		}
	}))
	defer ts.Close()
	s := HTTPServer{Endpoint: ts.URL + "/", KeyID: "key-1", PrivateKey: hex.EncodeToString(priv), Kind: KindManager}

	require.NoError(t, s.RequestResult(context.Background(), "rq 1", "om-1", RequestProposed, requestDoc{Proposal: "p-1"}))
	body, err := s.Events(context.Background(), "om-1")
	require.NoError(t, err)
	raw, _ := io.ReadAll(body)
	body.Close()
	assert.Contains(t, string(raw), "event: ready")
	_, err = s.Proposal(context.Background(), "p-1")
	var ae *APIError
	require.ErrorAs(t, err, &ae)
	assert.Equal(t, 403, ae.Status)
	assert.Equal(t, "orders from your AI are part of Plus and Pro", ae.Message)

	assert.Equal(t, []string{
		"POST /research/api/v1/dev/orders/requests/rq 1/result key=key-1 ok=true accept=", // the server sees it decoded
		"query caps=checks_origin%2Creplaces&executor=om-1&kind=order_manager",
		"GET /research/api/v1/dev/orders/executor/events key=key-1 ok=true accept=text/event-stream",
		"GET /research/api/v1/dev/orders/proposals/p-1 key=key-1 ok=true accept=",
	}, got)

	bad := HTTPServer{Endpoint: ts.URL, KeyID: "k", PrivateKey: "zz"}
	assert.ErrorContains(t, bad.RequestResult(context.Background(), "r", "e", "s", nil), "signing")
}

// An action the AI asked for through kdraigo is built on what this account
// holds, and proposed like any action.
func TestHandleBuild_Action(t *testing.T) {
	e, srv, x := rig(t)
	x.positions = nil
	b := BuildRequest{Request: "rq-a", Action: &ActionRequest{Kind: KindClose, Venue: "bybit_futures", Pair: "BTCUSDT"}}
	e.HandleBuild(context.Background(), b)
	assert.Equal(t, RequestRefused, srv.requests["rq-a"], "no position to close")
	assert.Contains(t, srv.requestDocs["rq-a"].Error, "no position")
	assert.Empty(t, srv.proposed)

	e.HandleBuild(context.Background(), BuildRequest{Request: "rq-b", Action: &ActionRequest{Kind: KindClose}})
	assert.Contains(t, srv.requestDocs["rq-b"].Error, "names no venue and pair")
}

func TestHandleBuild_ActionProposes(t *testing.T) {
	e, srv, x := holdingRig(t)
	e.HandleBuild(context.Background(), BuildRequest{Request: "rq-c", Action: &ActionRequest{Kind: KindMoveStop, Venue: "bybit_futures", Pair: "BTCUSDT", Stop: 64000}})
	require.Equal(t, RequestProposed, srv.requests["rq-c"], srv.requestDocs["rq-c"].Error)
	doc := srv.requestDocs["rq-c"]
	require.NotNil(t, doc.Action)
	assert.Equal(t, 64000.0, doc.Action.Stop)
	in := srv.proposed[len(srv.proposed)-1]
	assert.Equal(t, "rq-c", in.Request, "the proposal names the request it answers")
	assert.Equal(t, KindMoveStop, in.Kind)
	assert.Empty(t, x.placed, "a proposal places nothing")
}

// A venue is prepared once per symbol and reused until it is old (wiki bug #84).
func TestCachedVenues(t *testing.T) {
	n := 0
	x := &exchange{mark: 65000}
	f := Cached(func(context.Context, string) (orderexec.Venue, error) {
		n++
		if n == 2 {
			return nil, errors.New("timeout")
		}
		return x, nil
	}, time.Hour)
	for range 3 {
		v, err := f(context.Background(), "BTCUSDT")
		require.NoError(t, err)
		assert.Same(t, x, v)
	}
	_, _ = f(context.Background(), "btc/usdt")
	assert.Equal(t, 1, n, "the same symbol, however written, is prepared once")
	_, err := f(context.Background(), "ETHUSDT")
	assert.Error(t, err, "a failed preparation")
	_, err = f(context.Background(), "ETHUSDT")
	require.NoError(t, err, "is tried again")
	assert.Equal(t, 3, n)

	short := Cached(func(context.Context, string) (orderexec.Venue, error) { n++; return x, nil }, 0)
	_, _ = short(context.Background(), "BTCUSDT")
	_, _ = short(context.Background(), "BTCUSDT")
	assert.Equal(t, 5, n, "an expired one is prepared again")
}
