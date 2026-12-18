package instance

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/pocketbase/dbx"
	"github.com/pocketbase/pocketbase/core"

	"kidra/internal/collab/pullctx"
	"kidra/internal/collab/pulllock"
	"kidra/internal/collab/snapshot"
	"kidra/internal/collab/status"
)

const (
	partA = "8f3c1e2a-5b7d-4c90-9e21-7d4e5f6a8b90"
	partB = "1b2c3d4e-5f60-4a71-8b92-a3b4c5d6e7f8"
	partC = "2c3d4e5f-6071-4b82-9ca3-b4c5d6e7f809"
)

func countRecords(t *testing.T, app core.App, collection, filter string, params dbx.Params) int {
	t.Helper()
	n, err := app.CountRecords(collection, dbx.NewExp(filter, params))
	if err != nil {
		t.Fatal(err)
	}
	return int(n)
}

// UT-114: member B can't create an action on member A's session, nor view, list or
// claim A's action; A's own agent can. Sessions are written only by their user.
func TestUT114ActionRules(t *testing.T) {
	c := newClock()
	app := apiApp(t, c)
	a, tokenA := user(t, app, "a@example.com")
	b, tokenB := user(t, app, "b@example.com")
	project := create(t, app, Projects, map[string]any{"name": "Board A"})
	sessA := create(t, app, Sessions, map[string]any{"project": project.Id, "user": a.Id, "machine": "agent-a"})
	sessB := create(t, app, Sessions, map[string]any{"project": project.Id, "user": b.Id, "machine": "agent-b"})
	url := "/api/collections/" + Actions + "/records"
	body := func(session, createdBy string) string {
		return fmt.Sprintf(`{"session":%q,"createdBy":%q,"kind":"push","expectedHead":"abc1","state":"done","expires":"2099-01-01 00:00:00.000Z"}`, session, createdBy)
	}

	for _, r := range []request{
		{name: "B on A's session as B", method: http.MethodPost, url: url, body: body(sessA.Id, b.Id), token: tokenB, status: 400},
		{name: "B on A's session as A", method: http.MethodPost, url: url, body: body(sessA.Id, a.Id), token: tokenB, status: 400},
		{name: "A on B's session", method: http.MethodPost, url: url, body: body(sessB.Id, a.Id), token: tokenA, status: 400},
		{name: "no login", method: http.MethodPost, url: url, body: body(sessA.Id, a.Id), status: 400},
	} {
		r.run(t, app)
	}
	if n := countRecords(t, app, Actions, "1=1", nil); n != 0 {
		t.Fatalf("%d actions stored", n)
	}

	// A's own action: state and expiry are the server's.
	request{name: "A creates", method: http.MethodPost, url: url, body: body(sessA.Id, a.Id), token: tokenA, status: 200,
		contains: []string{`"state":"queued"`}}.run(t, app)
	action, err := app.FindFirstRecordByFilter(Actions, "session = {:s}", dbx.Params{"s": sessA.Id})
	if err != nil {
		t.Fatal(err)
	}
	if d := action.GetDateTime("expires").Time().Sub(c.Now()); d < ActionLifetime-time.Minute || d > ActionLifetime+time.Minute {
		t.Fatalf("expires in %v", d)
	}
	one := url + "/" + action.Id
	for _, r := range []request{
		{name: "B views", method: http.MethodGet, url: one, token: tokenB, status: 404, contains: []string{`"status":404`}},
		{name: "B lists", method: http.MethodGet, url: url, token: tokenB, status: 200, contains: []string{`"totalItems":0`}},
		{name: "B claims", method: http.MethodPatch, url: one, body: `{"state":"running"}`, token: tokenB, status: 404, contains: []string{`"status":404`}},
		{name: "A changes an expected value", method: http.MethodPatch, url: one, body: `{"state":"running","expectedHead":"abc2"}`, token: tokenA, status: 404, contains: []string{`"status":404`}},
		{name: "A skips running", method: http.MethodPatch, url: one, body: `{"state":"done"}`, token: tokenA, status: 400, contains: []string{`"status":400`}},
		{name: "A views", method: http.MethodGet, url: one, token: tokenA, status: 200, contains: []string{`"state":"queued"`}},
		{name: "A claims", method: http.MethodPatch, url: one, body: `{"state":"running"}`, token: tokenA, status: 200, contains: []string{`"state":"running"`}},
		{name: "A claims again", method: http.MethodPatch, url: one, body: `{"state":"running"}`, token: tokenA, status: 400, contains: []string{`"status":400`}},
		{name: "A finishes", method: http.MethodPatch, url: one, body: `{"state":"done","result":{"commit":"abc3"}}`, token: tokenA, status: 200, contains: []string{`"state":"done"`}},
		{name: "done is final", method: http.MethodPatch, url: one, body: `{"state":"failed"}`, token: tokenA, status: 400, contains: []string{`"status":400`}},
		{name: "A can't delete", method: http.MethodDelete, url: one, token: tokenA, status: 403, contains: []string{`"status":403`}},
	} {
		r.run(t, app)
	}

	// Sessions: created and updated only by their own user.
	surl := "/api/collections/" + Sessions + "/records"
	for _, r := range []request{
		{name: "B creates a session for A", method: http.MethodPost, url: surl, token: tokenB, status: 400,
			body: fmt.Sprintf(`{"project":%q,"user":%q,"machine":"x"}`, project.Id, a.Id)},
		{name: "B updates A's session", method: http.MethodPatch, url: surl + "/" + sessA.Id, token: tokenB, status: 404,
			body: `{"head":"abc"}`, contains: []string{`"status":404`}},
		{name: "A hands its session to B", method: http.MethodPatch, url: surl + "/" + sessA.Id, token: tokenA, status: 404,
			body: fmt.Sprintf(`{"user":%q}`, b.Id), contains: []string{`"status":404`}},
		{name: "A updates its session", method: http.MethodPatch, url: surl + "/" + sessA.Id, token: tokenA, status: 200,
			body: `{"head":"abc","state":"busy"}`, contains: []string{`"state":"busy"`}},
		{name: "B lists sessions", method: http.MethodGet, url: surl, token: tokenB, status: 200, contains: []string{`"totalItems":2`}},
	} {
		r.run(t, app)
	}
}

// UT-115, instance part: a claim after expires is refused, the agent may then mark the
// action expired, and ExpireDue expires the queued ones left.
func TestUT115Expiry(t *testing.T) {
	c := newClock()
	app := newApp(t, c)
	u := create(t, app, "users", map[string]any{"email": "a@example.com"})
	project := create(t, app, Projects, map[string]any{"name": "Board A"})
	sess := create(t, app, Sessions, map[string]any{"project": project.Id, "user": u.Id, "machine": "m"})
	newAction := func() *core.Record {
		return create(t, app, Actions, map[string]any{"session": sess.Id, "createdBy": u.Id, "kind": "push"})
	}
	x, y, z := newAction(), newAction(), newAction()

	c.Add(ActionLifetime + time.Second)
	r := reload(t, app, Actions, x.Id)
	r.Set("state", StateRunning)
	var te *TransitionError
	if err := app.Save(r); !errors.As(err, &te) || !te.Expired {
		t.Fatalf("late claim: %v", err)
	}
	r = reload(t, app, Actions, x.Id)
	r.Set("state", StateExpired)
	if err := app.Save(r); err != nil {
		t.Fatalf("agent marks expired: %v", err)
	}

	// z was claimed in time and keeps running.
	c.Add(-ActionLifetime)
	r = reload(t, app, Actions, z.Id)
	r.Set("state", StateRunning)
	if err := app.Save(r); err != nil {
		t.Fatal(err)
	}
	c.Add(ActionLifetime)

	n, err := ExpireDue(app, c.Now())
	if err != nil || n != 1 {
		t.Fatalf("ExpireDue = %d, %v", n, err)
	}
	for id, want := range map[string]string{x.Id: StateExpired, y.Id: StateExpired, z.Id: StateRunning} {
		if got := reload(t, app, Actions, id).GetString("state"); got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}
	// TODO(agent): the compare of every expected value (branch, HEAD, project and own
	// version, schematic hashes) → stale with the current values runs in the agent.
}

// UT-116: two agents claim the same action at once: one gets running, the other's
// update fails, although both loaded it while it was queued.
func TestUT116ConcurrentClaim(t *testing.T) {
	c := newClock()
	app := newApp(t, c)
	u := create(t, app, "users", map[string]any{"email": "a@example.com"})
	project := create(t, app, Projects, map[string]any{"name": "Board A"})
	sess := create(t, app, Sessions, map[string]any{"project": project.Id, "user": u.Id, "machine": "m"})
	for i := range 20 {
		action := create(t, app, Actions, map[string]any{"session": sess.Id, "createdBy": u.Id, "kind": "push"})
		first, second := reload(t, app, Actions, action.Id), reload(t, app, Actions, action.Id)
		errs := make([]error, 2)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for k, r := range []*core.Record{first, second} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				r.Set("state", StateRunning)
				errs[k] = app.Save(r)
			}()
		}
		close(start)
		wg.Wait()
		ok := 0
		for _, err := range errs {
			var te *TransitionError
			switch {
			case err == nil:
				ok++
			case errors.As(err, &te) && te.From == StateRunning:
			default:
				t.Fatalf("round %d: unexpected error %v", i, err)
			}
		}
		if ok != 1 {
			t.Fatalf("round %d: %d claims succeeded", i, ok)
		}
	}
}

// UT-117: pairs can't be updated or deleted through the API; the same pair created
// twice is stored once. Mapping and project fields only hooks write are protected too.
func TestUT117PairsAppendOnly(t *testing.T) {
	c := newClock()
	app := apiApp(t, c)
	_, tokenA := user(t, app, "a@example.com")
	project := create(t, app, Projects, map[string]any{"name": "Board A"})
	other := create(t, app, Projects, map[string]any{"name": "Board C"})
	mapping := create(t, app, PartMaps, map[string]any{"project": project.Id, "projectPartId": partA})
	pending := create(t, app, PartMaps, map[string]any{"project": project.Id, "projectPartId": partC, "pendingPull": PendingPull{Action: "act-1"}})
	x := create(t, app, "parts", map[string]any{"description": "10k"})
	y := create(t, app, "parts", map[string]any{"description": "22k"})
	url := "/api/collections/" + AgreedPairs + "/records"
	pair := fmt.Sprintf(`{"mapping":%q,"projectData":"kd1:aa","projectDisplay":"kp1:bb","ownData":"kd1:aa","commit":"0123abcd","source":"push","heldBack":["Value"]}`, mapping.Id)

	request{name: "create", method: http.MethodPost, url: url, body: pair, token: tokenA, status: 200, contains: []string{`"source":"push"`}}.run(t, app)
	request{name: "create again", method: http.MethodPost, url: url, body: pair, token: tokenA, status: 400, contains: []string{`validation_not_unique`}}.run(t, app)
	if n := countRecords(t, app, AgreedPairs, "1=1", nil); n != 1 {
		t.Fatalf("%d pairs stored", n)
	}
	stored, err := app.FindFirstRecordByFilter(AgreedPairs, "mapping = {:m}", dbx.Params{"m": mapping.Id})
	if err != nil {
		t.Fatal(err)
	}
	one := url + "/" + stored.Id
	for _, r := range []request{
		{name: "update", method: http.MethodPatch, url: one, body: `{"ownData":"kd1:cc"}`, token: tokenA, status: 403, contains: []string{`"status":403`}},
		{name: "delete", method: http.MethodDelete, url: one, token: tokenA, status: 403, contains: []string{`"status":403`}},
		{name: "list", method: http.MethodGet, url: url, token: tokenA, status: 200, contains: []string{`"totalItems":1`, `"ownData":"kd1:aa"`}},
	} {
		r.run(t, app)
	}

	// AddPair treats a stored pair as stored.
	p, err := PairFromRecord(stored)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.HeldBack) != 1 || p.Source != status.SourcePush || p.Created.IsZero() {
		t.Fatalf("pair %+v", p)
	}
	if created, err := AddPair(app, p, ""); err != nil || created {
		t.Fatalf("AddPair again = %v, %v", created, err)
	}
	p.Commit = "4567"
	if created, err := AddPair(app, p, ""); err != nil || !created {
		t.Fatalf("AddPair new = %v, %v", created, err)
	}

	// Fields only hooks may change.
	murl := "/api/collections/" + PartMaps + "/records/" + mapping.Id
	purl := "/api/collections/" + Projects + "/records/" + project.Id
	for _, r := range []request{
		{name: "mapping pendingPull", method: http.MethodPatch, url: murl, body: `{"pendingPull":{"action":"x"}}`, token: tokenA, status: 404, contains: []string{`"status":404`}},
		{name: "mapping importedSymbolHash", method: http.MethodPatch, url: murl, body: `{"importedSymbolHash":"x"}`, token: tokenA, status: 404, contains: []string{`"status":404`}},
		{name: "mapping rejectedAt", method: http.MethodPatch, url: murl, body: `{"rejectedAt":"2026-01-01 00:00:00.000Z"}`, token: tokenA, status: 404, contains: []string{`"status":404`}},
		{name: "mapping projectPartId", method: http.MethodPatch, url: murl, body: fmt.Sprintf(`{"projectPartId":%q}`, partB), token: tokenA, status: 404, contains: []string{`"status":404`}},
		{name: "mapping project", method: http.MethodPatch, url: murl, body: fmt.Sprintf(`{"project":%q}`, other.Id), token: tokenA, status: 404, contains: []string{`"status":404`}},
		{name: "mapping own part set while empty", method: http.MethodPatch, url: murl, body: fmt.Sprintf(`{"ownPart":%q}`, x.Id), token: tokenA, status: 200, contains: []string{x.Id}},
		{name: "mapping own part re-pointed", method: http.MethodPatch, url: murl, body: fmt.Sprintf(`{"ownPart":%q}`, y.Id), token: tokenA, status: 400, contains: []string{`"status":400`}},
		{name: "mapping own part cleared", method: http.MethodPatch, url: murl, body: `{"ownPart":""}`, token: tokenA, status: 400, contains: []string{`"status":400`}},
		{name: "pending import own part", method: http.MethodPatch, url: "/api/collections/" + PartMaps + "/records/" + pending.Id, body: fmt.Sprintf(`{"ownPart":%q}`, y.Id), token: tokenA, status: 400, contains: []string{`"status":400`}},
		{name: "mapping create with pendingPull", method: http.MethodPost, url: "/api/collections/" + PartMaps + "/records", token: tokenA, status: 400, contains: []string{`"status":400`},
			body: fmt.Sprintf(`{"project":%q,"projectPartId":%q,"ownPart":%q,"pendingPull":{"action":"x"}}`, other.Id, partB, y.Id)},
		{name: "mapping create with rejectedAt", method: http.MethodPost, url: "/api/collections/" + PartMaps + "/records", token: tokenA, status: 400, contains: []string{`"status":400`},
			body: fmt.Sprintf(`{"project":%q,"projectPartId":%q,"rejectedAt":"2026-01-01 00:00:00.000Z"}`, other.Id, partB)},
		{name: "mapping create with imported hashes", method: http.MethodPost, url: "/api/collections/" + PartMaps + "/records", token: tokenA, status: 400, contains: []string{`"status":400`},
			body: fmt.Sprintf(`{"project":%q,"projectPartId":%q,"importedSymbolHash":"h","importedFootprintHash":"h"}`, other.Id, partB)},
		{name: "mapping create", method: http.MethodPost, url: "/api/collections/" + PartMaps + "/records", token: tokenA, status: 200, contains: []string{partB},
			body: fmt.Sprintf(`{"project":%q,"projectPartId":%q,"ownPart":%q}`, other.Id, partB, y.Id)},
		{name: "project create in autoFollow", method: http.MethodPost, url: "/api/collections/" + Projects + "/records", body: `{"name":"Auto","updateMode":"autoFollow"}`, token: tokenA, status: 400, contains: []string{`"status":400`}},
		{name: "project to autoFollow", method: http.MethodPatch, url: purl, body: `{"updateMode":"autoFollow"}`, token: tokenA, status: 404, contains: []string{`"status":404`}},
		{name: "project rename", method: http.MethodPatch, url: purl, body: `{"name":"Board B"}`, token: tokenA, status: 200, contains: []string{`"name":"Board B"`}},
		{name: "project create defaults", method: http.MethodPost, url: "/api/collections/" + Projects + "/records", body: `{"name":"New"}`, token: tokenA, status: 200,
			contains: []string{`"updateMode":"manual"`, `"removeUnused":true`, `"autoFollowExcludedBranches":["release/*"]`}},
		{name: "project create explicit", method: http.MethodPost, url: "/api/collections/" + Projects + "/records", body: `{"name":"New2","removeUnused":false,"autoFollowExcludedBranches":[]}`, token: tokenA, status: 200,
			contains: []string{`"removeUnused":false`, `"autoFollowExcludedBranches":[]`}},
		{name: "project delete", method: http.MethodDelete, url: purl, token: tokenA, status: 403, contains: []string{`"status":403`}},
	} {
		r.run(t, app)
	}
}

// ownAheadEntry is a snapshot entry with own ahead of an exact base whose data were
// equal: the gate opens as soon as auto-follow is on.
func ownAheadEntry(mapping, part string) snapshot.Entry {
	v1 := status.Version{Data: "kd1:v1", Display: "kp1:d1"}
	project := v1
	in := status.Input{
		Mapped: true, OwnActive: true, Project: &project, FolderState: status.Committed, Own: "kd1:v2",
		Base:        &status.Base{Pair: status.Pair{Project: v1, Own: "kd1:v1", Commit: "c1", Source: status.SourcePush}, Exactness: status.ExactCommit},
		GitWritable: true,
	}
	return snapshot.Entry{ProjectPartID: part, MappingID: mapping, Input: in, Result: status.Evaluate(in)}
}

func projectAheadEntry(mapping, part string) snapshot.Entry {
	e := ownAheadEntry(mapping, part)
	e.Input.Own = "kd1:v1"
	e.Input.Project = &status.Version{Data: "kd1:v3"}
	e.Result = status.Evaluate(e.Input)
	return e
}

// UT-122, instance part: switching to manual during an auto-push lets the running push
// finish and drops the queued ones; switching back lists the parts per session and
// changes the mode only after confirmation of the current list.
func TestUT122UpdateModeSwitch(t *testing.T) {
	c := newClock()
	app := apiApp(t, c)
	a, tokenA := user(t, app, "a@example.com")
	b, _ := user(t, app, "b@example.com")
	project := create(t, app, Projects, map[string]any{"name": "Board A", "updateMode": ModeAutoFollow, "autoFollowExcludedBranches": []string{"release/*"}})
	other := create(t, app, Projects, map[string]any{"name": "Other", "updateMode": ModeAutoFollow})
	m1 := create(t, app, PartMaps, map[string]any{"project": project.Id, "projectPartId": partA})
	m2 := create(t, app, PartMaps, map[string]any{"project": project.Id, "projectPartId": partB})
	m3 := create(t, app, PartMaps, map[string]any{"project": project.Id, "projectPartId": partC})

	sessA := create(t, app, Sessions, map[string]any{"project": project.Id, "user": a.Id, "machine": "agent-a", "checkout": "/home/a/board",
		"snapshot": snapshot.Snapshot{Head: "aaa1", Branch: "refs/heads/main", Entries: []snapshot.Entry{
			ownAheadEntry(m1.Id, partA), projectAheadEntry(m2.Id, partB), ownAheadEntry(m3.Id, partC),
			{ProjectPartID: "unmapped"},
		}}})
	sessB := create(t, app, Sessions, map[string]any{"project": project.Id, "user": b.Id, "machine": "agent-b", "checkout": "/home/b/board",
		"snapshot": snapshot.Snapshot{Head: "bbb1", Branch: "feature/x", Entries: []snapshot.Entry{
			ownAheadEntry(m2.Id, partB), projectAheadEntry(m1.Id, partA),
		}}})
	create(t, app, Sessions, map[string]any{"project": project.Id, "user": b.Id, "machine": "agent-b", "checkout": "/home/b/release",
		"snapshot": snapshot.Snapshot{Head: "bbb2", Branch: "release/1.0", Entries: []snapshot.Entry{ownAheadEntry(m3.Id, partC)}}})
	create(t, app, Sessions, map[string]any{"project": project.Id, "user": b.Id, "machine": "agent-c"}) // no snapshot yet
	sessOther := create(t, app, Sessions, map[string]any{"project": other.Id, "user": a.Id, "machine": "agent-a"})

	action := func(session string, auto bool) *core.Record {
		r := create(t, app, Actions, map[string]any{"session": session, "createdBy": a.Id, "kind": "push", "auto": auto})
		return reload(t, app, Actions, r.Id)
	}
	running := action(sessA.Id, true)
	running.Set("state", StateRunning)
	if err := app.Save(running); err != nil {
		t.Fatal(err)
	}
	queued, manual, otherProject := action(sessA.Id, true), action(sessA.Id, false), action(sessOther.Id, true)

	purl := "/api/collections/" + Projects + "/records/" + project.Id
	request{name: "to manual", method: http.MethodPatch, url: purl, body: `{"updateMode":"manual"}`, token: tokenA, status: 200,
		contains: []string{`"updateMode":"manual"`}}.run(t, app)
	for id, want := range map[string]string{running.Id: StateRunning, queued.Id: StateExpired, manual.Id: StateQueued, otherProject.Id: StateQueued} {
		if got := reload(t, app, Actions, id).GetString("state"); got != want {
			t.Errorf("action %s: %s, want %s", id, got, want)
		}
	}
	if got := reload(t, app, Actions, queued.Id).GetString("result"); got != `{"reason":"updateModeManual"}` {
		t.Errorf("result %s", got)
	}
	// An agent that read the mode before the switch can't queue or claim auto-pushes.
	coll, err := app.FindCollectionByNameOrId(Actions)
	if err != nil {
		t.Fatal(err)
	}
	late := core.NewRecord(coll)
	late.Load(map[string]any{"session": sessA.Id, "createdBy": a.Id, "kind": "push", "auto": true})
	if err := app.Save(late); !errors.Is(err, ErrNotAutoFollow) {
		t.Fatalf("auto action in a manual project: %v", err)
	}
	if _, err := app.DB().Update(Projects, dbx.Params{"updateMode": ModeManual}, dbx.HashExp{"id": other.Id}).Execute(); err != nil {
		t.Fatal(err)
	}
	claim := reload(t, app, Actions, otherProject.Id)
	claim.Set("state", StateRunning)
	if err := app.Save(claim); !errors.Is(err, ErrNotAutoFollow) {
		t.Fatalf("claim of an auto action in a manual project: %v", err)
	}

	r := reload(t, app, Actions, running.Id)
	r.Set("state", StateDone)
	if err := app.Save(r); err != nil {
		t.Fatalf("running push finishes: %v", err)
	}

	// Switching back: not through the API; the list per session and branch first.
	request{name: "back to autoFollow", method: http.MethodPatch, url: purl, body: `{"updateMode":"autoFollow"}`, token: tokenA, status: 404,
		contains: []string{`"status":404`}}.run(t, app)
	list, err := AutoFollowCandidates(app, project.Id)
	if err != nil {
		t.Fatal(err)
	}
	type row struct{ session, branch, part string }
	var got []row
	for _, cand := range list {
		got = append(got, row{cand.Session, cand.Branch, cand.ProjectPartID})
	}
	want := []row{{sessA.Id, "refs/heads/main", partC}, {sessA.Id, "refs/heads/main", partA}, {sessB.Id, "feature/x", partB}}
	if sessB.Id < sessA.Id {
		want = []row{want[2], want[0], want[1]}
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("candidates\n got %v\nwant %v", got, want)
	}
	if list[0].User == "" || list[0].Checkout == "" || list[0].Machine == "" {
		t.Fatalf("candidate %+v", list[0])
	}

	// A stale confirmation leaves the mode and returns the current list.
	current, err := ConfirmAutoFollow(app, project.Id, list[:2])
	if !errors.Is(err, ErrCandidatesChanged) || len(current) != 3 {
		t.Fatalf("stale confirm: %v, %d", err, len(current))
	}
	if mode := reload(t, app, Projects, project.Id).GetString("updateMode"); mode != ModeManual {
		t.Fatalf("mode %s after a stale confirm", mode)
	}
	if _, err := ConfirmAutoFollow(app, project.Id, list); err != nil {
		t.Fatal(err)
	}
	if mode := reload(t, app, Projects, project.Id).GetString("updateMode"); mode != ModeAutoFollow {
		t.Fatalf("mode %s after confirm", mode)
	}
}

// UT-123: with a pull pending for part X, renaming X's manufacturer passes and bumps X's
// version; a member edit of X is refused; importpart's save with the pending action id
// passes. The lock lifts when pendingPull is cleared.
func TestUT123PullLock(t *testing.T) {
	c := newClock()
	app := newApp(t, c)
	man := create(t, app, "manufacturers", map[string]any{"name": "Yageo"})
	x := create(t, app, "parts", map[string]any{"description": "10k", "manufacturer": man.Id})
	project := create(t, app, Projects, map[string]any{"name": "Board A"})
	mapping := create(t, app, PartMaps, map[string]any{"project": project.Id, "projectPartId": partA, "ownPart": x.Id,
		"pendingPull": PendingPull{Action: "act-1", PullRequest: "https://example.com/pr/1", OwnVersion: "kd1:o"}})

	before := reload(t, app, "parts", x.Id).GetInt("version")
	m := reload(t, app, "manufacturers", man.Id)
	m.Set("name", "Yageo Corp")
	if err := app.SaveNoValidate(m); err != nil {
		t.Fatalf("manufacturer rename: %v", err)
	}
	if after := reload(t, app, "parts", x.Id).GetInt("version"); after != before+1 {
		t.Fatalf("version %d → %d", before, after)
	}

	r := reload(t, app, "parts", x.Id)
	r.Set("description", "member edit")
	var le *pulllock.LockedError
	if err := app.SaveNoValidate(r); !errors.As(err, &le) || le.Project != "Board A" {
		t.Fatalf("member edit: %v", err)
	}

	r = reload(t, app, "parts", x.Id)
	r.Set("description", "pulled")
	if err := app.SaveNoValidateWithContext(pullctx.WithPendingAction(context.Background(), "act-2"), r); !errors.As(err, &le) {
		t.Fatalf("other action: %v", err)
	}
	if err := app.SaveNoValidateWithContext(pullctx.WithPendingAction(context.Background(), "act-1"), r); err != nil {
		t.Fatalf("importpart save: %v", err)
	}

	// Snapshot sources see the pending pull, then the rejection.
	pulls, err := Pulls{App: app, Project: project.Id}.Pulls(context.Background())
	if err != nil || pulls[mapping.Id].State != status.PullPending {
		t.Fatalf("pulls %v, %v", pulls, err)
	}
	mr := reload(t, app, PartMaps, mapping.Id)
	mr.Set("pendingPull", nil)
	mr.Set("rejectedAt", c.Now())
	if err := app.Save(mr); err != nil {
		t.Fatal(err)
	}
	pulls, err = Pulls{App: app, Project: project.Id}.Pulls(context.Background())
	if err != nil || pulls[mapping.Id].State != status.PullRejected || pulls[mapping.Id].RejectedAt.IsZero() {
		t.Fatalf("pulls %v, %v", pulls, err)
	}
	r = reload(t, app, "parts", x.Id)
	r.Set("description", "member edit")
	if err := app.SaveNoValidate(r); err != nil {
		t.Fatalf("after the pull: %v", err)
	}
}

// UT-124: two pending server-mode imports in one project without an own part are both
// stored; a second mapping to the same own part in the project is refused (another
// project may map it).
func TestUT124PartialUniqueOwnPart(t *testing.T) {
	c := newClock()
	app := newApp(t, c)
	x := create(t, app, "parts", map[string]any{"description": "10k"})
	project := create(t, app, Projects, map[string]any{"name": "Board A"})
	other := create(t, app, Projects, map[string]any{"name": "Board B"})
	collection, err := app.FindCollectionByNameOrId(PartMaps)
	if err != nil {
		t.Fatal(err)
	}
	save := func(projectID, part, own string) error {
		r := core.NewRecord(collection)
		r.Set("project", projectID)
		r.Set("projectPartId", part)
		r.Set("ownPart", own)
		if own == "" {
			r.Set("pendingPull", PendingPull{Action: "act-" + part[:4]})
		}
		return app.Save(r)
	}
	if err := save(project.Id, partA, ""); err != nil {
		t.Fatalf("first import: %v", err)
	}
	if err := save(project.Id, partB, ""); err != nil {
		t.Fatalf("second import: %v", err)
	}
	if err := save(project.Id, partC, x.Id); err != nil {
		t.Fatalf("first mapping: %v", err)
	}
	if err := save(project.Id, "3d4e5f60-7182-4c93-8db4-c5d6e7f8091a", x.Id); err == nil {
		t.Fatal("second mapping to the same own part stored")
	}
	if err := save(project.Id, partC, ""); err == nil {
		t.Fatal("same project part mapped twice")
	}
	if err := save(other.Id, partC, x.Id); err != nil {
		t.Fatalf("other project: %v", err)
	}
	mappings, err := Mappings(app, project.Id)
	if err != nil || len(mappings) != 3 {
		t.Fatalf("mappings %v, %v", mappings, err)
	}
}

// The id fields follow the UUID v4 convention (A1).
func TestUUIDIds(t *testing.T) {
	c := newClock()
	app := newApp(t, c)
	project := create(t, app, Projects, map[string]any{"name": "Board A"})
	if len(project.Id) != 36 || project.Id[14] != '4' {
		t.Fatalf("id %q", project.Id)
	}
	for _, name := range []string{Projects, PartMaps, AgreedPairs, Sessions, Actions} {
		coll, err := app.FindCollectionByNameOrId(name)
		if err != nil {
			t.Fatal(err)
		}
		id := coll.Fields.GetByName("id").(*core.TextField)
		if id.Min != 36 || id.Max != 36 || id.Pattern == "" || id.AutogeneratePattern == "" {
			t.Fatalf("%s id field %+v", name, id)
		}
	}
}

// Unmap is a soft delete: it sets unmappedAt (the server's time) and keeps the pairs;
// members can't delete a mapping, unmap during a pending pull or change an unmapped
// one. The part can be mapped again, the new mapping sees the old pairs, and an
// unmapped mapping takes no lock.
func TestUnmapSoftDelete(t *testing.T) {
	c := newClock()
	app := apiApp(t, c)
	_, tokenA := user(t, app, "a@example.com")
	project := create(t, app, Projects, map[string]any{"name": "Board A"})
	x := create(t, app, "parts", map[string]any{"description": "10k"})
	y := create(t, app, "parts", map[string]any{"description": "22k"})
	mapping := create(t, app, PartMaps, map[string]any{"project": project.Id, "projectPartId": partA, "ownPart": x.Id})
	locked := create(t, app, PartMaps, map[string]any{"project": project.Id, "projectPartId": partB, "ownPart": y.Id,
		"pendingPull": PendingPull{Action: "act-1"}})
	for _, commit := range []string{"c1", "c2"} {
		if _, err := AddPair(app, status.Pair{Mapping: mapping.Id, Project: status.Version{Data: "kd1:a"}, Own: "kd1:a",
			Commit: commit, Source: status.SourcePush}, ""); err != nil {
			t.Fatal(err)
		}
	}
	// PocketBase stores an empty date as '', which the partial indexes rely on.
	var raw string
	if err := app.DB().NewQuery("SELECT unmappedAt FROM projectPartMaps WHERE id = {:id}").Bind(dbx.Params{"id": mapping.Id}).Row(&raw); err != nil || raw != "" {
		t.Fatalf("empty unmappedAt stored as %q, %v", raw, err)
	}

	base := "/api/collections/" + PartMaps + "/records"
	one := base + "/" + mapping.Id
	for _, r := range []request{
		{name: "delete", method: http.MethodDelete, url: one, token: tokenA, status: 403, contains: []string{`"status":403`}},
		{name: "create unmapped", method: http.MethodPost, url: base, token: tokenA, status: 400, contains: []string{`"status":400`},
			body: fmt.Sprintf(`{"project":%q,"projectPartId":%q,"unmappedAt":"2026-01-01 00:00:00.000Z"}`, project.Id, partC)},
		{name: "unmap during a pull", method: http.MethodPatch, url: base + "/" + locked.Id, token: tokenA, status: 400,
			body: `{"unmappedAt":"2026-01-01 00:00:00.000Z"}`, contains: []string{`"status":400`}},
		{name: "unmap", method: http.MethodPatch, url: one, token: tokenA, status: 200,
			body: `{"unmappedAt":"2000-01-01 00:00:00.000Z"}`, contains: []string{`"unmappedAt":"2`}},
		{name: "un-unmap", method: http.MethodPatch, url: one, token: tokenA, status: 404,
			body: `{"unmappedAt":""}`, contains: []string{`"status":404`}},
		{name: "change after unmap", method: http.MethodPatch, url: one, token: tokenA, status: 404,
			body: `{"ownPart":""}`, contains: []string{`"status":404`}},
	} {
		r.run(t, app)
	}
	unmapped := reload(t, app, PartMaps, mapping.Id)
	if at := unmapped.GetDateTime("unmappedAt").Time(); at.Year() == 2000 || c.Now().Sub(at).Abs() > time.Minute {
		t.Fatalf("unmappedAt %v, want the server's time", at)
	}
	if n := countRecords(t, app, AgreedPairs, "mapping = {:m}", dbx.Params{"m": mapping.Id}); n != 2 {
		t.Fatalf("%d pairs after unmap", n)
	}
	if mappings, err := Mappings(app, project.Id); err != nil || len(mappings) != 1 || mappings[0].ID != locked.Id {
		t.Fatalf("mappings %v, %v", mappings, err)
	}
	if pairs, err := (Pairs{App: app, Project: project.Id}).Pairs(context.Background()); err != nil || len(pairs) != 0 {
		t.Fatalf("pairs of unmapped mappings %v, %v", pairs, err)
	}

	// Map again: allowed by the partial indexes; the history comes along.
	request{name: "re-map", method: http.MethodPost, url: base, token: tokenA, status: 200, contains: []string{partA},
		body: fmt.Sprintf(`{"project":%q,"projectPartId":%q,"ownPart":%q}`, project.Id, partA, x.Id)}.run(t, app)
	remapped, err := app.FindFirstRecordByFilter(PartMaps, "projectPartId = {:p} && unmappedAt = ''", dbx.Params{"p": partA})
	if err != nil {
		t.Fatal(err)
	}
	pairs, err := Pairs{App: app, Project: project.Id}.Pairs(context.Background())
	if err != nil || len(pairs[remapped.Id]) != 2 || pairs[remapped.Id][0].Mapping != remapped.Id {
		t.Fatalf("pairs after re-map %v, %v", pairs, err)
	}

	// Lock: taken by the pending pull, not once the mapping is unmapped (by the app).
	if _, ok, err := (MapPulls{}).PendingPull(app, y.Id); err != nil || !ok {
		t.Fatalf("lock before unmap: %v, %v", ok, err)
	}
	lr := reload(t, app, PartMaps, locked.Id)
	lr.Set("unmappedAt", c.Now())
	if err := app.Save(lr); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := (MapPulls{}).PendingPull(app, y.Id); err != nil || ok {
		t.Fatalf("lock after unmap: %v, %v", ok, err)
	}
	if pulls, err := (Pulls{App: app, Project: project.Id}).Pulls(context.Background()); err != nil || len(pulls) != 0 {
		t.Fatalf("pulls %v, %v", pulls, err)
	}
}
