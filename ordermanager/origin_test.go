package ordermanager

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kdraigo/dev_sdk/orderplan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// accept_proposals_from is the owner's own list; unset is [local], so a
// browser AI's order reaches no manager whose owner did not add hosted.
func TestAcceptProposalsFrom(t *testing.T) {
	c := testConfig()
	assert.Equal(t, []string{OriginLocal}, c.AcceptsFrom())
	assert.True(t, c.Accepts(""), "an older research_service names no origin: local")
	assert.True(t, c.Accepts(OriginLocal))
	assert.False(t, c.Accepts(OriginHosted))
	assert.Contains(t, c.originRefusal(OriginHosted), "a browser AI (claude.ai, ChatGPT)")
	assert.Contains(t, c.originRefusal(OriginHosted), "accept_proposals_from")

	c.AcceptProposalsFrom = []string{OriginLocal, OriginHosted}
	assert.True(t, c.Accepts(OriginHosted))
	assert.Empty(t, c.originRefusal(OriginHosted))

	c.AcceptProposalsFrom = []string{"web"}
	assert.Contains(t, strings.Join(c.Problems(), "\n"), `accept_proposals_from "web"`)
	c.AcceptProposalsFrom = []string{}
	assert.Contains(t, strings.Join(c.Problems(), "\n"), "accept_proposals_from is empty")

	path := filepath.Join(t.TempDir(), "orders.yaml")
	require.NoError(t, os.WriteFile(path, []byte(Template), 0o600))
	loaded, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, []string{OriginLocal}, loaded.AcceptProposalsFrom, "the template says it out loud")
}

// A browser AI's plan or action is refused before anything else unless the
// owner listed hosted; once listed, the proposal is journalled with its
// origin.
func TestHandleBuild_Origin(t *testing.T) {
	e, srv, _ := rig(t)
	e.AsManager("om")
	ctx := context.Background()

	b := buildLong("rq-1")
	b.Origin = OriginHosted
	e.HandleBuild(ctx, b)
	assert.Empty(t, srv.proposed, "nothing is proposed")
	assert.Equal(t, RequestRefused, srv.requests["rq-1"])
	assert.Contains(t, srv.requestDocs["rq-1"].Error, "accept_proposals_from")

	e.HandleBuild(ctx, BuildRequest{Request: "rq-2", Origin: OriginHosted, Action: &ActionRequest{Kind: "close", Venue: "bybit_futures", Pair: "BTCUSDT"}})
	assert.Equal(t, RequestRefused, srv.requests["rq-2"])
	assert.Contains(t, srv.requestDocs["rq-2"].Error, "accept_proposals_from", "actions too")

	e.cfg.AcceptProposalsFrom = []string{OriginLocal, OriginHosted}
	b = buildLong("rq-3")
	b.Origin = OriginHosted
	e.HandleBuild(ctx, b)
	require.Equal(t, RequestProposed, srv.requests["rq-3"])
	origin, ok := e.journal.BuiltFrom(srv.requestDocs["rq-3"].Proposal)
	assert.True(t, ok)
	assert.Equal(t, OriginHosted, origin)

	e.HandleBuild(ctx, buildLong("rq-4"))
	origin, ok = e.journal.BuiltFrom(srv.requestDocs["rq-4"].Proposal)
	assert.True(t, ok)
	assert.Equal(t, OriginLocal, origin, "no origin is local")
}

// An order manager places a confirmed proposal only if it built it, for the
// origin kdraigo names now, and that origin is still in its list:
// research_service's word alone is not enough.
func TestHandle_ManagerPlacesOnlyWhatItBuilt(t *testing.T) {
	e, srv, x := rig(t)
	e.AsManager("om")
	ctx := context.Background()

	p, _, err := e.Propose(ctx, ProposeInput{DrawingID: "ai_1", EntryType: orderplan.AtMarket})
	require.NoError(t, err)
	srv.confirm(p.ID)
	e.Handle(ctx, p.ID)
	assert.Empty(t, x.placed)
	assert.Equal(t, []string{p.ID + " failed"}, srv.reports)
	assert.Contains(t, srv.results[p.ID].Error, "did not build this proposal")

	e.cfg.AcceptProposalsFrom = []string{OriginLocal, OriginHosted}
	e.HandleBuild(ctx, buildLong("rq-1"))
	local := srv.requestDocs["rq-1"].Proposal
	srv.proposals[local].Origin = OriginHosted
	srv.confirm(local)
	e.Handle(ctx, local)
	assert.Empty(t, x.placed)
	assert.Contains(t, srv.results[local].Error, "built for an order from local")

	b := buildLong("rq-2")
	b.Origin = OriginHosted
	e.HandleBuild(ctx, b)
	hosted := srv.requestDocs["rq-2"].Proposal
	srv.proposals[hosted].Origin = OriginHosted
	srv.confirm(hosted)
	e.cfg.AcceptProposalsFrom = nil // the owner took hosted out before the yes
	e.Handle(ctx, hosted)
	assert.Empty(t, x.placed)
	assert.Contains(t, srv.results[hosted].Error, "takes no proposals from a browser AI")

	e.HandleBuild(ctx, buildLong("rq-3"))
	ok := srv.requestDocs["rq-3"].Proposal
	srv.confirm(ok)
	e.Handle(ctx, ok)
	assert.Equal(t, []string{"BUY MARKET 0.01", "bracket SELL 0.01 tp 67000 sl 64000"}, x.placed, "built here, local, confirmed: placed")
}

// The journal keeps what was built across a restart, apart from what was
// placed.
func TestJournal_Built(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	j, err := OpenJournal(path)
	require.NoError(t, err)
	require.NoError(t, j.Built("p-1", OriginHosted))
	require.NoError(t, j.Built("p-2", ""))
	require.NoError(t, j.Started("p-1", "h"))

	again, err := OpenJournal(path)
	require.NoError(t, err)
	o, ok := again.BuiltFrom("p-1")
	assert.True(t, ok)
	assert.Equal(t, OriginHosted, o)
	o, _ = again.BuiltFrom("p-2")
	assert.Equal(t, OriginLocal, o)
	_, ok = again.BuiltFrom("p-3")
	assert.False(t, ok)
	assert.Equal(t, "started", again.State("p-1"), "a build line does not change what was placed")
	assert.Equal(t, "", again.State("p-2"))
}
