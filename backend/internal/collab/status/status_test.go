package status

import (
	"testing"
)

func pv(data, display string) *Version { return &Version{Data: data, Display: display} }

func pair(projectData, projectDisplay, own string, src Source) Pair {
	return Pair{Project: Version{projectData, projectDisplay}, Own: own, Commit: "c", Source: src}
}

func exact(p Pair) *Base { return &Base{Pair: p, Exactness: ExactCommit} }

// base input: mapped, own active, committed folder, git writable.
func in(project *Version, own string, base *Base) Input {
	return Input{Mapped: true, OwnActive: true, Project: project, Own: own, Base: base,
		GitWritable: true, LastCommit: "last", LastFingerprint: "fp"}
}

func TestUT28RuleList(t *testing.T) {
	v1 := pv("d1", "p1")
	b11 := exact(pair("d1", "p1", "d1", SourcePush))
	tests := []struct {
		name   string
		in     Input
		status Status
		rule   int
	}{
		{"1 unmapped", Input{}, Unmapped, 1},
		{"2 pull pending", Input{Mapped: true, Pull: PullPending}, PullPendingStatus, 2},
		{"3 pull rejected", Input{Mapped: true, Pull: PullRejected}, PullRejectedStatus, 3},
		{"4 own missing", Input{Mapped: true}, OwnMissing, 4},
		{"5 invalid", Input{Mapped: true, OwnActive: true, FolderState: Invalid}, InvalidStatus, 5},
		{"6 not in checkout", Input{Mapped: true, OwnActive: true}, NotInCheckout, 6},
		{"7 adopted", Input{Mapped: true, OwnActive: true, Project: v1, FolderState: AdoptedUncommitted}, AdoptedNotCommitted, 7},
		{"8 in sync", in(v1, "d1", nil), InSync, 8},
		{"9 no base", in(v1, "o1", nil), Diverged, 9},
		{"10 in sync by base", in(v1, "o1", exact(pair("d1", "p1", "o1", SourcePull))), InSync, 10},
		{"10 partial", in(v1, "o1", exact(Pair{Project: *v1, Own: "o1", HeldBack: []string{"MPN"}, Source: SourcePush})), InSyncPartial, 10},
		{"10 accepted", in(v1, "o1", exact(pair("d1", "p1", "o1", SourceAccept))), DivergedAccepted, 10},
		{"11 shallow", func() Input { i := in(v1, "d2", b11); i.Shallow = true; return i }(), ProjectOlder, 11},
		{"11 behind", func() Input { i := in(v1, "d2", b11); i.Behind = true; return i }(), ProjectOlder, 11},
		{"12 own ahead", in(v1, "d2", b11), OwnAhead, 12},
		{"13 project ahead", in(pv("d2", "p1"), "d1", b11), ProjectAhead, 13},
		{"14 diverged", in(pv("d2", "p1"), "d3", b11), Diverged, 14},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := Evaluate(tt.in)
			if r.Status != tt.status || r.Rule != tt.rule {
				t.Fatalf("got %s (rule %d), want %s (rule %d)", r.Status, r.Rule, tt.status, tt.rule)
			}
		})
	}
}

// TestUT29Example walks the system design's example (Alice's 10k resistor, Carol's
// project changes) step by step.
func TestUT29Example(t *testing.T) {
	type step struct {
		name     string
		project  *Version
		own      string
		base     *Base
		status   Status
		autoPush bool
		paused   bool
	}
	v1, v2, v3, v5 := pv("v1", "p"), pv("v2", "p"), pv("v3", "p"), pv("v5", "p")
	steps := []step{
		{"Alice adds the part", v1, "v1", exact(pair("v1", "p", "v1", SourceAdopt)), InSync, false, false},
		{"Alice fixes the footprint", v1, "v2", exact(pair("v1", "p", "v1", SourceAdopt)), OwnAhead, true, false},
		{"after the push", v2, "v2", exact(pair("v2", "p", "v2", SourcePush)), InSync, false, false},
		{"Carol changes the MPN", v3, "v2", exact(pair("v2", "p", "v2", SourcePush)), ProjectAhead, false, false},
		{"Alice pulls", v3, "v3'", exact(pair("v3", "p", "v3'", SourcePull)), InSync, false, false},
		{"Alice changes the value", v3, "v4", exact(pair("v3", "p", "v3'", SourcePull)), OwnAhead, false, true},
		{"Carol changes the footprint", v5, "v4", exact(pair("v3", "p", "v3'", SourcePull)), Diverged, false, false},
	}
	for _, s := range steps {
		i := in(s.project, s.own, s.base)
		i.AutoFollow = true
		r := Evaluate(i)
		if r.Status != s.status || r.AutoPush != s.autoPush || r.Paused != s.paused {
			t.Errorf("%s: got %s autoPush=%v paused=%v, want %s %v %v", s.name, r.Status, r.AutoPush, r.Paused, s.status, s.autoPush, s.paused)
		}
		if r.AddPair != nil {
			t.Errorf("%s: unexpected AddPair (the base already is the pair)", s.name)
		}
	}
}

func TestUT30DisplayOnly(t *testing.T) {
	base := exact(pair("d1", "p1", "d1", SourcePush))
	r := Evaluate(in(pv("d1", "p2"), "d1", base))
	if r.Status != ProjectAhead {
		t.Fatalf("display changed: got %s, want project ahead", r.Status)
	}
	r = Evaluate(in(pv("d1", "p2"), "d1", nil))
	if r.Status != InSync || r.AddPair == nil {
		t.Fatalf("no base: got %s AddPair=%v, want in sync with AddPair", r.Status, r.AddPair)
	}
	want := Pair{Project: Version{"d1", "p2"}, Own: "d1", Commit: "last", Fingerprint: "fp", Source: SourceEqual}
	if r.AddPair.Project != want.Project || r.AddPair.Own != want.Own || r.AddPair.Commit != want.Commit ||
		r.AddPair.Fingerprint != want.Fingerprint || r.AddPair.Source != want.Source {
		t.Fatalf("AddPair = %+v, want %+v", *r.AddPair, want)
	}
	// Data equal against a base with other versions: in sync and the pair is added.
	r = Evaluate(in(pv("d2", "p1"), "d2", base))
	if r.Status != InSync || r.AddPair == nil {
		t.Fatalf("equal again: got %s AddPair=%v", r.Status, r.AddPair)
	}
}

func TestUT31InSyncUncommitted(t *testing.T) {
	i := in(pv("d1", "p1"), "d1", nil)
	i.FolderState = Uncommitted
	r := Evaluate(i)
	if r.Status != InSync || r.AddPair != nil {
		t.Fatalf("got %s AddPair=%v, want in sync without AddPair", r.Status, r.AddPair)
	}
}

func TestUT32AutoPush(t *testing.T) {
	for _, ex := range []Exactness{ExactCommit, ExactFingerprint} {
		i := in(pv("d1", "p1"), "d2", &Base{Pair: pair("d1", "p1", "d1", SourcePush), Exactness: ex})
		i.AutoFollow = true
		r := Evaluate(i)
		if r.Status != OwnAhead || !r.AutoPush || r.Paused || r.WaitingForGit {
			t.Fatalf("%v: got %+v, want own ahead with AutoPush", ex, r)
		}
	}
	// Manual mode: own ahead, nothing automatic.
	r := Evaluate(in(pv("d1", "p1"), "d2", exact(pair("d1", "p1", "d1", SourcePush))))
	if r.Status != OwnAhead || r.AutoPush || r.Paused {
		t.Fatalf("manual: got %+v", r)
	}
	// Uncommitted folder: the gate stays closed, not paused.
	i := in(pv("d1", "p1"), "d2", exact(pair("d1", "p1", "d1", SourcePush)))
	i.AutoFollow, i.FolderState = true, Uncommitted
	if r := Evaluate(i); r.AutoPush || r.Paused {
		t.Fatalf("uncommitted: got %+v", r)
	}
}

func TestUT33Paused(t *testing.T) {
	cases := map[string]*Base{
		"weak":     {Pair: pair("d1", "p1", "d1", SourcePush), Exactness: Weak},
		"partial":  exact(Pair{Project: Version{"d1", "p1"}, Own: "o1", HeldBack: []string{"MPN"}, Source: SourcePush}),
		"accepted": exact(pair("d1", "p1", "o1", SourceAccept)),
		"pull":     exact(pair("d1", "p1", "o1", SourcePull)),
	}
	for name, base := range cases {
		i := in(pv("d1", "p1"), "o2", base)
		i.AutoFollow = true
		r := Evaluate(i)
		if r.Status != OwnAhead || r.AutoPush || !r.Paused {
			t.Errorf("%s: got %+v, want own ahead, paused", name, r)
		}
	}
}

func TestUT34WaitingForGit(t *testing.T) {
	i := in(pv("d1", "p1"), "d2", exact(pair("d1", "p1", "d1", SourcePush)))
	i.AutoFollow, i.GitWritable = true, false
	r := Evaluate(i)
	if r.Status != OwnAhead || r.AutoPush || r.Paused || !r.WaitingForGit {
		t.Fatalf("got %+v, want own ahead waiting for git", r)
	}
}

func TestUT100RuleOrder(t *testing.T) {
	r := Evaluate(Input{Mapped: true, Pull: PullPending, OwnActive: false, Project: pv("d", "p")})
	if r.Status != PullPendingStatus {
		t.Errorf("pull pending, own inactive: got %s", r.Status)
	}
	r = Evaluate(Input{Mapped: true, Pull: PullRejected, OwnActive: true, Project: nil})
	if r.Status != PullRejectedStatus {
		t.Errorf("pull rejected, not in checkout: got %s", r.Status)
	}
	i := in(nil, "d2", exact(pair("d1", "p1", "d1", SourcePush)))
	i.FolderState, i.AutoFollow = Invalid, true
	r = Evaluate(i)
	if r.Status != InvalidStatus || r.AddPair != nil || r.AutoPush {
		t.Errorf("invalid with base: got %+v", r)
	}
}
