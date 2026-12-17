// Package status evaluates the status of one mapping (project part ↔ own part) in one
// checkout (detailed design, module 2, "Rule list"). Evaluate is a pure function: the
// agent collects its inputs (package snapshot, with the base from package history) and
// sends the result with the session snapshot.
package status

import (
	"slices"
	"time"
)

// Version is a project version (data and display hash) or, with Display empty, an own
// version.
type Version struct {
	Data    string `json:"data"`              // kd1:…
	Display string `json:"display,omitempty"` // kp1:…, empty for own versions
}

// Source says how an agreed pair came about.
type Source string

const (
	SourcePush   Source = "push"
	SourcePull   Source = "pull"
	SourceAdopt  Source = "adopt"
	SourceImport Source = "import"
	SourceHand   Source = "hand"
	SourceAccept Source = "accept"
	SourceEqual  Source = "equal"
)

// Pair is one agreed pair of a mapping: a project version and an own version both
// sides agreed on, anchored to a commit. Pairs are never changed, only appended.
type Pair struct {
	ID          string    `json:"id,omitempty"`
	Mapping     string    `json:"mapping,omitempty"`
	Project     Version   `json:"project"`
	Own         string    `json:"own"`                   // own data hash
	Commit      string    `json:"commit,omitempty"`      // empty for an adopt pair not anchored yet
	TreeID      string    `json:"treeId,omitempty"`      // adopt pairs: the part folder's tree id
	Fingerprint string    `json:"fingerprint,omitempty"` // patch-id of the commit's change to the folder
	HeldBack    []string  `json:"heldBack,omitempty"`    // fields held back by a partial push
	Source      Source    `json:"source"`
	Created     time.Time `json:"created"`
}

// Exactness says how sure the base is.
type Exactness int

const (
	// ExactCommit: the pair's commit is in HEAD's history.
	ExactCommit Exactness = iota
	// ExactFingerprint: the pair's commit was rewritten (rebase, cherry-pick); a commit
	// in HEAD's history with the same change fingerprint took its place.
	ExactFingerprint
	// Weak: no candidate is in HEAD's history; the newest one whose project version
	// appears in it. Its status is shown, auto-follow never acts on it.
	Weak
)

func (e Exactness) String() string {
	switch e {
	case ExactCommit:
		return "exact"
	case ExactFingerprint:
		return "exact-fingerprint"
	case Weak:
		return "weak"
	}
	return "unknown"
}

// Base is the pair a checkout compares both sides against.
type Base struct {
	Pair      Pair
	Exactness Exactness
}

// FolderState is the git state of the part folder in the checkout.
type FolderState int

const (
	// Committed: the folder's working tree and index match HEAD.
	Committed FolderState = iota
	// Uncommitted: the folder has staged or unstaged changes.
	Uncommitted
	// AdoptedUncommitted: the folder is not in HEAD, but an adopt pair of the mapping
	// has its current tree id.
	AdoptedUncommitted
	// Invalid: part.json in the working tree fails module 1 validation.
	Invalid
)

// PullState is the state of the mapping's Kidra pull.
type PullState int

const (
	PullNone PullState = iota
	PullPending
	PullMerged
	PullRejected
)

// Input is everything Evaluate needs for one mapping in one checkout.
type Input struct {
	Mapped      bool
	OwnActive   bool
	Project     *Version // nil: part folder not in this checkout, or Invalid
	FolderState FolderState
	Own         string
	Pull        PullState
	Base        *Base
	Behind      bool // HEAD is an ancestor of a branch with a newer pair
	Shallow     bool // shallow, or partial and offline
	AutoFollow  bool // project mode is auto-follow and the branch isn't excluded
	GitWritable bool // no merge/rebase in progress, HEAD not detached

	// LastCommit is the last commit in HEAD's history that changed the part folder
	// and LastFingerprint its change fingerprint; a found-equal pair is anchored there.
	LastCommit      string
	LastFingerprint string
}

// Status is the evaluated status of a mapping.
type Status string

const (
	Unmapped            Status = "unmapped"
	PullPendingStatus   Status = "pullPending"
	PullRejectedStatus  Status = "pullRejected"
	OwnMissing          Status = "ownMissing" // own part missing or inactive
	InvalidStatus       Status = "invalid"
	NotInCheckout       Status = "notInCheckout"
	AdoptedNotCommitted Status = "adoptedNotCommitted"
	InSync              Status = "inSync"
	InSyncPartial       Status = "inSyncPartial"
	DivergedAccepted    Status = "divergedAccepted"
	Diverged            Status = "diverged"
	ProjectOlder        Status = "projectOlder"
	OwnAhead            Status = "ownAhead"
	ProjectAhead        Status = "projectAhead"
)

// Result is the outcome of Evaluate.
type Result struct {
	Status Status
	// Rule is the number of the rule that matched (1–14), for diagnostics and tests.
	Rule int
	// AddPair is set when the agent found both sides equal and should record the pair
	// (source equal).
	AddPair *Pair
	// AutoPush: auto-follow pushes the complete own part now.
	AutoPush bool
	// Paused: own ahead with auto-follow on, but the base is weak or the base pair's
	// data differ ("auto-follow paused: push once").
	Paused bool
	// WaitingForGit: own ahead, the gate's base conditions hold, but git is busy (merge
	// or rebase in progress, detached HEAD).
	WaitingForGit bool
	HeldBack      []string
}

// Evaluate checks the rules top to bottom; the first match wins.
func Evaluate(in Input) Result {
	switch {
	case !in.Mapped:
		return Result{Status: Unmapped, Rule: 1}
	case in.Pull == PullPending:
		return Result{Status: PullPendingStatus, Rule: 2}
	case in.Pull == PullRejected:
		return Result{Status: PullRejectedStatus, Rule: 3}
	case !in.OwnActive:
		return Result{Status: OwnMissing, Rule: 4}
	case in.FolderState == Invalid:
		return Result{Status: InvalidStatus, Rule: 5}
	case in.Project == nil:
		return Result{Status: NotInCheckout, Rule: 6}
	case in.FolderState == AdoptedUncommitted:
		return Result{Status: AdoptedNotCommitted, Rule: 7}
	}
	project := *in.Project
	base := in.Base

	if project.Data == in.Own && (base == nil || project.Display == base.Pair.Project.Display) {
		r := Result{Status: InSync, Rule: 8}
		alreadyBase := base != nil && base.Pair.Project == project && base.Pair.Own == in.Own
		if in.FolderState == Committed && !alreadyBase && in.LastCommit != "" {
			r.AddPair = &Pair{
				Project:     project,
				Own:         in.Own,
				Commit:      in.LastCommit,
				Fingerprint: in.LastFingerprint,
				Source:      SourceEqual,
			}
		}
		return r
	}
	if base == nil {
		return Result{Status: Diverged, Rule: 9}
	}
	bp := base.Pair
	switch {
	case project == bp.Project && in.Own == bp.Own:
		switch {
		case bp.Source == SourceAccept:
			return Result{Status: DivergedAccepted, Rule: 10}
		case len(bp.HeldBack) > 0:
			return Result{Status: InSyncPartial, Rule: 10, HeldBack: slices.Clone(bp.HeldBack)}
		}
		return Result{Status: InSync, Rule: 10}
	case project == bp.Project && (in.Shallow || in.Behind):
		return Result{Status: ProjectOlder, Rule: 11}
	case project == bp.Project:
		r := Result{Status: OwnAhead, Rule: 12, HeldBack: slices.Clone(bp.HeldBack)}
		if in.AutoFollow {
			baseOK := base.Exactness != Weak && bp.Project.Data == bp.Own
			switch {
			case !baseOK:
				r.Paused = true
			case !in.GitWritable:
				r.WaitingForGit = true
			case in.FolderState == Committed:
				r.AutoPush = true
			}
		}
		return r
	case in.Own == bp.Own:
		return Result{Status: ProjectAhead, Rule: 13}
	}
	return Result{Status: Diverged, Rule: 14}
}
