package behaviour

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"
)

// Trigger and claim states of claims-eval.
const (
	StateInert        = "inert"
	StateVerified     = "verified"
	StateCovered      = "covered"
	StateRefuted      = "refuted"
	StateUnverifiable = "unverifiable"
)

// Ladder is the ladder record the skills write.
type Ladder struct {
	SchemaVersion    int         `json:"schema_version"`
	HeadSHA          *string     `json:"head_sha"`
	BaseSHA          *string     `json:"base_sha"`
	TerraformVersion *string     `json:"terraform_version"`
	Pins             []Pin       `json:"pins"`
	Runs             []LadderRun `json:"runs"`
	Coverage         Coverage    `json:"coverage"`
}

// Pin is one provider the ladder pinned.
type Pin struct {
	Source  string `json:"source"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// LadderRun is one level run for one trigger.
type LadderRun struct {
	TriggerID     string        `json:"trigger_id"`
	Level         string        `json:"level"`
	State         string        `json:"state"`
	Reason        *string       `json:"reason"`
	FixtureSHA256 *string       `json:"fixture_sha256"`
	Control       *string       `json:"control"`
	Observations  *Observations `json:"observations"`
}

// Observations are the allowlisted projection of a run, per revision.
type Observations struct {
	Base []Observation `json:"base"`
	Head []Observation `json:"head"`
	// Fixture and Sandbox are what the ladder records about the scratch
	// trees and the sandbox; claims-eval does not read them.
	Fixture json.RawMessage `json:"fixture,omitempty"`
	Sandbox json.RawMessage `json:"sandbox,omitempty"`
}

// Observation is one evaluated case: an expression for some inputs at L1,
// or the planned attribute at L3 and L4.
type Observation struct {
	Case  string `json:"case"`
	Known *bool  `json:"known"`
	// WhollyUnknown is set when the whole value is unknown, not only a part.
	WhollyUnknown *bool                      `json:"wholly_unknown,omitempty"`
	UnknownInputs []string                   `json:"unknown_inputs,omitempty"`
	Inputs        map[string]json.RawMessage `json:"inputs,omitempty"`
	Length        *int64                     `json:"length,omitempty"`
	// Value is the value, with null at the unknown parts of a partly
	// unknown one; absent when wholly unknown, sensitive or redacted.
	Value            json.RawMessage `json:"value,omitempty"`
	Sensitive        bool            `json:"sensitive,omitempty"`
	Redacted         bool            `json:"redacted,omitempty"`
	Action           *string         `json:"action,omitempty"`
	UnchangedVsPrior *bool           `json:"unchanged_vs_prior,omitempty"`
	// UnknownMask is the after_unknown projection: true for a wholly
	// unknown value, else the value's shape with true where it is unknown.
	UnknownMask json.RawMessage `json:"unknown_mask,omitempty"`
	// Error is set when the plan of the case failed in the subject; such
	// a case has no output.
	Error *bool `json:"error,omitempty"`
}

// Coverage is the plan coverage of the credentialed example plans.
type Coverage struct {
	Class    string            `json:"class"`
	Examples []CoverageExample `json:"examples"`
}

// CoverageExample is one planned example.
type CoverageExample struct {
	Dir        string              `json:"dir"`
	Head       string              `json:"head"`
	Base       *string             `json:"base"`
	Addresses  []string            `json:"addresses"`
	Attributes map[string][]string `json:"attributes,omitempty"`
	// ModuleCalls maps each module call of the example whose local source
	// resolves into the repository to the directory it resolves to, "." for
	// the root module.
	ModuleCalls map[string]string `json:"module_calls,omitempty"`
}

// EvalReport is the output of mtf-facts claims-eval.
type EvalReport struct {
	SchemaVersion int            `json:"schema_version"`
	Triggers      []TriggerState `json:"triggers"`
	// Capped echoes the behaviour report's capped: triggers past the cap
	// have no state and are unverifiable.
	Capped          int          `json:"capped"`
	Claims          []ClaimState `json:"claims"`
	DiscardedClaims []Discarded  `json:"discarded_claims"`
}

// TriggerState is the state of one trigger.
type TriggerState struct {
	ID     string `json:"id"`
	State  string `json:"state"`
	Reason string `json:"reason"`
	// Changes are the (case, attribute) pairs of the sweep that differ
	// between base and head, for a trigger the sweep decided.
	Changes []Change `json:"changes,omitempty"`
	// Complete is set for a trigger the sweep reads (L1, L2 or L3), not
	// inert and not refuted: true when every such level ran with a valid
	// control, every required case was observed at both revisions and every
	// observation could be compared.
	Complete *bool `json:"complete,omitempty"`
	// Outstanding are the ids "<trigger>|<level>|<case>|<attribute>" of the
	// differences no verified claim explains, sorted; set with Complete,
	// except past maxOutstanding, where Complete is false.
	Outstanding []string `json:"outstanding,omitzero"`
	// EvidenceDigest binds Outstanding to the evidence; see evidenceDigest.
	// Set only when Outstanding is not empty.
	EvidenceDigest string `json:"evidence_digest,omitempty"`
	// Limit is a Limit* token, set on an unverifiable trigger whose only
	// cause is a review tool limit. An optional field.
	Limit string `json:"limit,omitempty"`
}

// ClaimState is the state of one valid claim.
type ClaimState struct {
	ClaimID   string `json:"claim_id"`
	State     string `json:"state"`
	Reason    string `json:"reason"`
	TriggerID string `json:"trigger_id"`
	Revision  string `json:"revision"`
	// Outside are the cases out of the claim's scope, "<level>|<case>",
	// where the claim does not hold or is not shown. Only for a claim with a
	// scope. An optional field.
	Outside []string `json:"outside,omitempty"`
}

// maxOutstanding caps the outstanding ids of one trigger. Past it the
// trigger is incomplete and lists none.
const maxOutstanding = 256

// plannedClasses are the plan classes of an example that produced a plan.
var plannedClasses = []string{"planned", "planned-no-changes"}

var (
	shaPattern     = regexp.MustCompile(`^[0-9a-f]{40}$`)
	levelPattern   = regexp.MustCompile(`^(L[0-9]|compat)$`)
	coverageAddrRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	casePattern    = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,64}$`)
)

// ReadBehaviour reads a behaviour report.
func ReadBehaviour(file string) (*Report, error) {
	data, err := readCapped(file)
	if err != nil {
		return nil, fmt.Errorf("behaviour: %w", err)
	}
	var r Report
	if err := decodeStrict(data, &r); err != nil {
		return nil, fmt.Errorf("behaviour: %w", err)
	}
	if r.SchemaVersion != SchemaVersion {
		return nil, fmt.Errorf("behaviour: want schema_version %d", SchemaVersion)
	}
	seen := map[string]bool{}
	for _, t := range r.Triggers {
		if !triggerIDPattern.MatchString(t.ID) || seen[t.ID] {
			return nil, fmt.Errorf("behaviour: trigger id %q is malformed or used twice", t.ID)
		}
		seen[t.ID] = true
		if t.ExampleVersionFloor && !exampleFloor(t) {
			return nil, fmt.Errorf("behaviour: trigger %s is not an example version floor", t.ID)
		}
		if t.Follows != nil && len(t.Levels) > 0 {
			return nil, fmt.Errorf("behaviour: trigger %s follows other triggers and selects levels", t.ID)
		}
		for _, id := range t.Follows {
			if !triggerIDPattern.MatchString(id) {
				return nil, fmt.Errorf("behaviour: trigger %s follows %q, which is not a trigger id", t.ID, id)
			}
		}
		cases := map[string]bool{}
		for _, c := range t.Cases {
			if cases[c.ID] {
				return nil, fmt.Errorf("behaviour: trigger %s lists case %q twice", t.ID, c.ID)
			}
			cases[c.ID] = true
		}
	}
	return &r, nil
}

// ReadLadder reads a ladder record. Unknown fields are refused.
func ReadLadder(file string) (*Ladder, error) {
	data, err := readCapped(file)
	if err != nil {
		return nil, fmt.Errorf("ladder: %w", err)
	}
	var l Ladder
	if err := decodeStrict(data, &l); err != nil {
		return nil, fmt.Errorf("ladder: %w", err)
	}
	if why := l.check(); why != "" {
		return nil, fmt.Errorf("ladder: %s", why)
	}
	return &l, nil
}

// Bind refuses a record that does not name the given commits. A record
// with runs needs both; an empty record may be read without them.
func (l *Ladder) Bind(headSHA, baseSHA string) error {
	if len(l.Runs) > 0 && (headSHA == "" || baseSHA == "") {
		return errors.New("ladder: a record with runs needs --head-sha and --base-sha")
	}
	if headSHA != "" && deref(l.HeadSHA) != headSHA {
		return fmt.Errorf("ladder: head_sha %q is not the head commit %q", deref(l.HeadSHA), headSHA)
	}
	if baseSHA != "" && deref(l.BaseSHA) != baseSHA {
		return fmt.Errorf("ladder: base_sha %q is not the base commit %q", deref(l.BaseSHA), baseSHA)
	}
	return nil
}

func (l *Ladder) check() string {
	switch {
	case l.SchemaVersion != SchemaVersion:
		return fmt.Sprintf("want schema_version %d", SchemaVersion)
	case l.HeadSHA != nil && !shaPattern.MatchString(*l.HeadSHA), l.BaseSHA != nil && !shaPattern.MatchString(*l.BaseSHA):
		return "head_sha and base_sha are 40 lower-case hex digits or null"
	case l.Pins == nil || l.Runs == nil || l.Coverage.Examples == nil:
		return "pins, runs and coverage.examples must be arrays"
	case len(l.Runs) > 0 && (l.HeadSHA == nil || l.BaseSHA == nil):
		return "a record with runs must name its head_sha and base_sha"
	case !slices.Contains([]string{"complete", "partial", "none"}, l.Coverage.Class):
		return "coverage.class is not complete, partial or none"
	}
	for _, r := range l.Runs {
		switch {
		case !triggerIDPattern.MatchString(r.TriggerID):
			return fmt.Sprintf("run trigger_id %q is not a trigger id", r.TriggerID)
		case !levelPattern.MatchString(r.Level):
			return fmt.Sprintf("run level %q is not a level", r.Level)
		case r.State != "ran" && r.State != "unverifiable":
			return fmt.Sprintf("run state %q is not ran or unverifiable", r.State)
		case r.Control != nil && *r.Control != "valid" && *r.Control != "invalid":
			return fmt.Sprintf("run control %q is not valid, invalid or null", *r.Control)
		}
		if r.Observations != nil {
			for _, o := range slices.Concat(r.Observations.Base, r.Observations.Head) {
				if o.Known == nil {
					return "an observation has no known field"
				}
				if !casePattern.MatchString(o.Case) {
					return fmt.Sprintf("observation case %q does not match %s", o.Case, casePattern)
				}
				if o.Length != nil && *o.Length < 0 {
					return "an observation has a negative length"
				}
				if o.Action != nil && !slices.Contains(planActions, *o.Action) {
					return fmt.Sprintf("observation action %q is not a plan action", *o.Action)
				}
			}
		}
	}
	for _, e := range l.Coverage.Examples {
		for _, a := range e.Addresses {
			if !coverageAddrRe.MatchString(a) {
				return fmt.Sprintf("coverage address %q is malformed", a)
			}
		}
		for call, dir := range e.ModuleCalls {
			if !coverageAddrRe.MatchString(call) || dir != "." && !safeRelPath(dir) {
				return fmt.Sprintf("coverage module call %q -> %q is malformed", call, dir)
			}
		}
	}
	return ""
}

// Evaluate computes the state of every trigger and every valid claim. A
// claim is decided at its own revision. A trigger is refuted when one of
// its claims is. A trigger that selects L1 or L3 is decided by the tool's
// own sweep (see sweep): verified when no case differs between base and
// head, or every difference is explained by verified claims, and its cases
// reach every difference there can be (see inconclusive). A trigger
// that selects L4 is covered when its address, and changed attribute, are
// in a planned example and none of its claims is unverifiable. A merged
// trigger that selects both needs both, and is then covered. Anything else
// is unverifiable. A trigger the sweep reads also carries complete, its
// outstanding differences and their evidence digest.
func Evaluate(b *Report, l *Ladder, claims []Claim, discarded []Discarded) *EvalReport {
	r := &EvalReport{SchemaVersion: SchemaVersion, Triggers: []TriggerState{}, Claims: []ClaimState{},
		DiscardedClaims: append([]Discarded{}, discarded...), Capped: b.Capped}
	byTrigger := map[string][]ClaimState{}
	claimsOf := map[string][]Claim{}
	verified := map[string]bool{}
	for _, c := range claims {
		cs := evalClaim(c, l)
		r.Claims = append(r.Claims, cs)
		byTrigger[c.Node] = append(byTrigger[c.Node], cs)
		claimsOf[c.Node] = append(claimsOf[c.Node], c)
		verified[c.ClaimID] = cs.State == StateVerified
	}
	inert := map[string]bool{}
	for _, e := range b.Entries {
		if e.Inert {
			for _, id := range e.TriggerIDs {
				inert[id] = true
			}
		}
	}
	f := &followEval{byID: map[string]Trigger{}, states: map[string]TriggerState{}, visiting: map[string]bool{},
		claims: byTrigger, inert: inert}
	for _, t := range b.Triggers {
		f.byID[t.ID] = t
		if t.Follows == nil {
			f.states[t.ID] = evalTrigger(t, l, byTrigger[t.ID], claimsOf[t.ID], verified, inert[t.ID])
		}
	}
	for _, t := range b.Triggers {
		r.Triggers = append(r.Triggers, f.state(t.ID))
	}
	return r
}

// followEval decides the followers once every other trigger is decided.
type followEval struct {
	byID     map[string]Trigger
	states   map[string]TriggerState
	visiting map[string]bool
	claims   map[string][]ClaimState
	inert    map[string]bool
}

// state is the state of a trigger. A follower is unverifiable unless every
// trigger it follows is verified or covered; it is then covered when one of
// them is, else verified. A follow id that names no trigger, or a cycle,
// leaves it unverifiable, as does a claim of it that is not verified.
func (f *followEval) state(id string) TriggerState {
	if ts, ok := f.states[id]; ok {
		return ts
	}
	ts := TriggerState{ID: id, State: StateUnverifiable}
	t := f.byID[id]
	f.visiting[id] = true
	defer func() {
		delete(f.visiting, id)
		f.states[id] = ts
	}()
	if f.inert[id] {
		ts.State, ts.Reason = StateInert, "the entry is inert"
		return ts
	}
	for _, c := range f.claims[id] {
		if c.State == StateRefuted {
			ts.State, ts.Reason = StateRefuted, "claim "+c.ClaimID+" is refuted: "+c.Reason
			return ts
		}
	}
	for _, c := range f.claims[id] {
		if c.State != StateVerified {
			ts.Reason = "claim " + c.ClaimID + " of it is " + c.State
			return ts
		}
	}
	if len(t.Follows) == 0 {
		ts.State, ts.Reason = StateVerified, "no expression of its module reads it"
		return ts
	}
	covered := false
	for _, fid := range t.Follows {
		switch _, known := f.byID[fid]; {
		case !known:
			ts.Reason = "it follows " + fid + ", which is no trigger of the report"
			return ts
		case f.visiting[fid]:
			ts.Reason = "its follows form a cycle through " + fid
			return ts
		}
		switch fs := f.state(fid); fs.State {
		case StateCovered:
			covered = true
		case StateVerified:
		default:
			ts.Reason = "it follows " + fid + ", which is " + fs.State
			return ts
		}
	}
	ts.State, ts.Reason = StateVerified, "every trigger it follows is verified: "+strings.Join(t.Follows, ", ")
	if covered {
		ts.State, ts.Reason = StateCovered, "every trigger it follows is verified or covered: "+strings.Join(t.Follows, ", ")
	}
	return ts
}

func evalTrigger(t Trigger, l *Ladder, states []ClaimState, claims []Claim, verified map[string]bool, inert bool) TriggerState {
	ts := TriggerState{ID: t.ID, State: StateUnverifiable}
	if inert {
		ts.State, ts.Reason = StateInert, "the entry is inert"
		return ts
	}
	for _, c := range states {
		if c.State == StateRefuted {
			ts.State, ts.Reason = StateRefuted, "claim "+c.ClaimID+" is refuted: "+c.Reason
			return ts
		}
	}
	if len(t.Levels) == 0 {
		ts.Reason = cmp.Or(deref(t.Reason), "the trigger selects no level")
		return ts
	}
	// Each family of levels the trigger selects must decide it: the sweep
	// (L1, L2, L3), the plan coverage (L4) and the compat rules. A merged
	// trigger can select more than one; one family never stands in for
	// another.
	var why []string
	sweepOK, done := true, ""
	if slices.Contains(t.Levels, LevelL1) || slices.Contains(t.Levels, LevelL2) || slices.Contains(t.Levels, LevelL3) {
		res := sweep(t, l, claims, verified)
		ts.Changes = res.changes
		ts.Outstanding = []string{}
		var open []Change
		for _, c := range res.changes {
			if !c.Explained {
				open = append(open, c)
				ts.Outstanding = append(ts.Outstanding, t.ID+"|"+c.Level+"|"+c.Case+"|"+c.Attribute)
			}
		}
		slices.Sort(ts.Outstanding)
		complete := res.complete
		// Shown or not, a difference says nothing of one the cases miss.
		if missed := inconclusive(t); missed != "" {
			complete = false
			if res.complete {
				res.why = strings.TrimPrefix(res.why+"; "+missed, "; ")
			}
		}
		switch {
		case len(ts.Outstanding) > maxOutstanding:
			// Too many to list for a finding to explain: incomplete, with no
			// ids and no digest.
			complete, ts.Outstanding = false, nil
			res.why = fmt.Sprintf("more than %d unexplained differences", maxOutstanding)
		case len(open) > 0:
			ts.EvidenceDigest = evidenceDigest(l, t.ID, ts.Outstanding, open, res.pairs)
		}
		ts.Complete = &complete
		sweepOK = res.why == ""
		if sweepOK {
			done = "no case of the sweep differs between base and head"
			if len(res.changes) > 0 {
				done = fmt.Sprintf("verified claims state both sides of all %d differences", len(res.changes))
			}
		} else {
			why = append(why, res.why)
		}
	}
	unchecked := slices.ContainsFunc(states, func(c ClaimState) bool { return c.State == StateUnverifiable })
	coveredOK, argOnly := true, false
	if slices.Contains(t.Levels, LevelL4) {
		ok, cov, arg := covered(t, l)
		argOnly = arg
		switch {
		case ok && !unchecked:
			done = cov
		case ok:
			coveredOK = false
			why = append(why, "a claim of it is unverifiable")
		default:
			coveredOK = false
			why = append(why, cov)
		}
	}
	if slices.Contains(t.Levels, LevelCompat) {
		coveredOK = false
		why = append(why, "the compat rules decide a version floor change")
	}
	// The sweep's completeness is the trigger's: a family other than the
	// sweep that did not decide it makes it incomplete.
	if ts.Complete != nil && !coveredOK {
		*ts.Complete = false
	}
	switch {
	case sweepOK && coveredOK && slices.Contains(t.Levels, LevelL4):
		ts.State, ts.Reason = StateCovered, done
	case sweepOK && coveredOK:
		ts.State, ts.Reason = StateVerified, done
	default:
		ts.Reason = cmp.Or(strings.Join(why, "; "), "no level the trigger selects decided it")
		switch {
		// An unverifiable claim is a cause of its own.
		case unchecked:
		// A file the classifier could not read is unverifiable for that alone.
		case t.Limit == LimitFileSize || t.Limit == LimitParser:
			ts.Limit = t.Limit
		case len(why) == 1 && argOnly:
			ts.Limit = LimitModuleCallArg
		case len(why) == 1 && !sweepOK && t.Limit == LimitNoInputStates && len(t.Cases) == 0:
			ts.Limit = LimitNoInputStates
		}
	}
	return ts
}

// covered reports whether the trigger's address, and changed attribute,
// are in a planned example. arg is set when it is not covered only because
// a plan shows no module call argument: an address under the call planned.
func covered(t Trigger, l *Ladder) (ok bool, why string, arg bool) {
	if t.Address == nil {
		return false, "the trigger has no address a plan can show", false
	}
	for part := range strings.SplitSeq(deref(t.Reason), "; ") {
		if slices.ContainsFunc(uncoveredReasons, func(r string) bool { return strings.HasPrefix(part, r) }) {
			return false, part, false
		}
	}
	addr := *t.Address
	dir := path.Dir(t.File)
	// The classifier gives L4 to an output the change adds to an example
	// nothing else calls. A plan lists no output, but it evaluated this one.
	addedOutput := t.ChangeKind == KindAdded && strings.HasPrefix(addr, "output.")
	for _, e := range l.Coverage.Examples {
		if !slices.Contains(plannedClasses, e.Head) {
			continue
		}
		if addedOutput && e.Dir == dir {
			return true, "the plan of " + e.Dir + " evaluated the output it adds", false
		}
		for _, a := range e.Addresses {
			if !addressMatch(a, addr, dir, e) {
				continue
			}
			// A call the change adds to a module takes inputs of callers the
			// example does not stand for; one in the example itself does not.
			if t.Attribute == nil && (e.Dir == dir || !strings.HasPrefix(addr, "module.")) {
				return true, fmt.Sprintf("%s is planned in %s", a, e.Dir), false
			}
			if strings.HasPrefix(addr, "module.") {
				// A plan shows no module call argument: an address under
				// the call does not show the argument reached it.
				if !arg {
					arg, why = true, fmt.Sprintf("%s is planned in %s, but a plan shows no module call argument", a, e.Dir)
				}
				continue
			}
			// A dynamic block plans as the blocks it generates. A lifecycle
			// argument is no planned attribute, so it is never covered.
			if strings.HasPrefix(*t.Attribute, "lifecycle.") {
				continue
			}
			top, _, _ := strings.Cut(strings.TrimPrefix(*t.Attribute, "dynamic."), ".")
			if slices.Contains(e.Attributes[a], top) {
				return true, fmt.Sprintf("%s.%s is planned in %s", a, top, e.Dir), false
			}
		}
	}
	if arg {
		return false, why, true
	}
	return false, "the address and changed attribute are in no planned example", false
}

// addressMatch matches a plan config address to a trigger address of a
// block in dir. In the example's own directory the address must be equal.
// Elsewhere the plan address must be under exactly one module call of the
// example, and that call must resolve to dir: a same-named block of any
// other module never matches. A module call trigger matches every address
// under that module call.
func addressMatch(plan, trig, dir string, e CoverageExample) bool {
	if e.Dir == dir {
		return plan == trig || strings.HasPrefix(trig, "module.") && strings.HasPrefix(plan, trig+".")
	}
	rest, ok := strings.CutPrefix(plan, "module.")
	if !ok {
		return false
	}
	call, rest, ok := strings.Cut(rest, ".")
	if to, known := e.ModuleCalls[call]; !ok || !known || to != dir {
		return false
	}
	if strings.HasPrefix(trig, "module.") {
		return strings.HasPrefix(rest, trig+".")
	}
	return rest == trig
}

// validRuns returns the runs of a trigger at the levels that ran with a
// valid control.
func validRuns(l *Ladder, id string, levels []string) []LadderRun {
	var out []LadderRun
	for _, r := range l.Runs {
		// An L1, L2 or L3 run counts only with the hash of the fixture it ran.
		fixture := r.Level != LevelL1 && r.Level != LevelL2 && r.Level != LevelL3 || r.FixtureSHA256 != nil && *r.FixtureSHA256 != ""
		if r.TriggerID == id && slices.Contains(levels, r.Level) && r.State == "ran" &&
			r.Control != nil && *r.Control == "valid" && fixture {
			out = append(out, r)
		}
	}
	return out
}

// verdict of one observation for a claim.
type verdict int

const (
	vSkip verdict = iota // the observation is not about the claim
	vSupport
	vContradict
	vUnknown // about the claim, but its value cannot decide it
)

// maxReasonCases caps the cases a claim's reason names; Outside holds all.
const maxReasonCases = 4

// evalClaim decides one claim from the valid runs at its levels. A claim with
// a scope is judged on the cases in it alone; the cases out of it where it
// does not hold, or a failed plan or a hidden value does not show it, go to
// Outside, so a scope never hides them.
func evalClaim(c Claim, l *Ladder) ClaimState {
	cs := ClaimState{ClaimID: c.ClaimID, State: StateUnverifiable, TriggerID: c.Node, Revision: c.Revision}
	levels := predicateLevels[c.PredicateType]
	if slices.Contains(neverFromL2, c.PredicateType) {
		levels = slices.DeleteFunc(slices.Clone(levels), func(lv string) bool { return lv == LevelL2 })
	}
	runs := validRuns(l, c.Node, levels)
	if len(runs) == 0 {
		cs.Reason = fmt.Sprintf("no %s run of %s with a valid control", strings.Join(levels, " or "), c.Node)
		return cs
	}
	unscoped := c
	unscoped.Scope = nil
	support, unknown, inScope, noPlan := 0, 0, 0, 0
	refuted := ""
	for _, r := range runs {
		if r.Observations == nil {
			continue
		}
		obs := r.Observations.Head
		if c.Revision == "base" {
			obs = r.Observations.Base
		}
		for _, o := range obs {
			if !c.inScope(o.Inputs) {
				if v := judge(unscoped, o); failed(o) || v == vContradict || v == vUnknown {
					cs.Outside = append(cs.Outside, r.Level+"|"+o.Case)
				}
				continue
			}
			inScope++
			if failed(o) {
				noPlan++
			}
			switch judge(c, o) {
			case vContradict:
				refuted = cmp.Or(refuted, fmt.Sprintf("%s %s case %q contradicts it", r.Level, c.Revision, o.Case))
			case vSupport:
				support++
			case vUnknown:
				unknown++
			}
		}
	}
	slices.Sort(cs.Outside)
	switch {
	case refuted != "":
		cs.State, cs.Reason = StateRefuted, refuted
	case unknown > 0:
		cs.Reason = fmt.Sprintf("%d observations are unknown, sensitive or redacted", unknown)
	case inScope == 0 && len(c.Scope) > 0:
		cs.Reason = fmt.Sprintf("no %s case is in its scope (%s)", c.Revision, c.scopeText())
	case noPlan == inScope && len(c.Scope) > 0:
		cs.Reason = fmt.Sprintf("every case in its scope (%s) failed to plan", c.scopeText())
	case support == 0:
		cs.Reason = "no observation is about the claim"
	default:
		cs.State, cs.Reason = StateVerified, fmt.Sprintf("%d observations support it", support)
		if len(c.Scope) == 0 {
			break
		}
		cs.Reason += fmt.Sprintf(", only in the cases it names (%s)", c.scopeText())
		if noPlan > 0 {
			cs.Reason += fmt.Sprintf("; %d of the cases it names failed to plan", noPlan)
		}
		if len(cs.Outside) > 0 {
			shown := cs.Outside[:min(len(cs.Outside), maxReasonCases)]
			cs.Reason += "; outside them it does not hold or is not shown in " + strings.Join(shown, ", ")
			if more := len(cs.Outside) - len(shown); more > 0 {
				cs.Reason += fmt.Sprintf(" and %d more", more)
			}
		}
	}
	return cs
}

// judge is the verdict of one observation on a claim.
func judge(c Claim, o Observation) verdict {
	if failed(o) || !c.inScope(o.Inputs) {
		return vSkip // a failed plan has no output; a case out of scope is not judged
	}
	known := o.Known != nil && *o.Known
	hidden := o.Sensitive || o.Redacted || !known || o.Value == nil
	switch c.PredicateType {
	case PredExprUnknown:
		if len(o.UnknownInputs) == 0 {
			return vSkip
		}
		// Only a wholly unknown value counts: a list of known length with
		// unknown elements is not.
		if o.WhollyUnknown != nil {
			return pick(*o.WhollyUnknown)
		}
		return pick(!known && o.Length == nil)
	case PredExprLengthKnown:
		if len(o.UnknownInputs) == 0 {
			return vSkip
		}
		if !known && o.Length == nil {
			return vContradict
		}
		if c.Length == nil {
			return vSupport
		}
		if o.Length == nil {
			return vUnknown
		}
		return pick(*o.Length == *c.Length)
	case PredExprEquals:
		if len(o.UnknownInputs) > 0 || !sameInputs(o.Inputs, c.Inputs) {
			return vSkip
		}
		if hidden {
			return vUnknown
		}
		return pick(jsonEqual(o.Value, c.Expected))
	case PredInputFiltered:
		if len(o.UnknownInputs) > 0 || !holds(o.Inputs[c.Input], c.Value) {
			return vSkip
		}
		if hidden {
			return vUnknown
		}
		var out []json.RawMessage
		if json.Unmarshal(o.Value, &out) != nil {
			return vUnknown
		}
		return pick(holdsAny(out, c.Value) == c.Kept)
	case PredPlanUnknown:
		return pick(!known)
	case PredPlanUnchanged:
		if o.UnchangedVsPrior == nil && known {
			return vSkip
		}
		if !known || o.Sensitive || o.Redacted {
			return vUnknown
		}
		return pick(*o.UnchangedVsPrior)
	case PredPlanAction:
		if o.Action == nil {
			return vSkip
		}
		return pick(*o.Action == c.Action)
	}
	return vSkip
}

func pick(ok bool) verdict {
	if ok {
		return vSupport
	}
	return vContradict
}

// sameInputs reports whether an observation's case sets every input the
// claim names to the claim's known value. Inputs the claim does not name
// may take any state.
func sameInputs(obs, claim map[string]json.RawMessage) bool {
	for k, v := range claim {
		w, ok := caseValue(obs[k])
		if !ok || !jsonEqual(v, w) {
			return false
		}
	}
	return true
}

// caseValue is the known value of a case input as an observation records
// it, a CaseInput object; ok is false for an unknown or omitted input, one
// with unknown elements, or anything else.
func caseValue(raw json.RawMessage) (json.RawMessage, bool) {
	if raw == nil {
		return nil, false
	}
	var in CaseInput
	if err := decodeStrict(raw, &in); err != nil || in.Unknown || in.Omitted || len(in.UnknownElements) > 0 {
		return nil, false
	}
	if in.Null {
		return json.RawMessage("null"), true
	}
	return in.Value, in.Value != nil
}

// holds reports whether a list input holds the marker value.
func holds(raw json.RawMessage, marker string) bool {
	var list []json.RawMessage
	v, ok := caseValue(raw)
	if !ok || json.Unmarshal(v, &list) != nil {
		return false
	}
	return holdsAny(list, marker)
}

func holdsAny(list []json.RawMessage, marker string) bool {
	want := `""`
	if marker == "null" {
		want = "null"
	}
	for _, el := range list {
		if string(bytes.TrimSpace(el)) == want {
			return true
		}
	}
	return false
}

// jsonEqual compares two JSON values, numbers by value.
func jsonEqual(a, b json.RawMessage) bool {
	x, err1 := canonical(a)
	y, err2 := canonical(b)
	return err1 == nil && err2 == nil && reflect.DeepEqual(x, y)
}

func canonical(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return canon(v), nil
}

func canon(v any) any {
	switch x := v.(type) {
	case json.Number:
		// big.Float keeps a huge exponent cheap, where big.Rat would expand it.
		if f, ok := new(big.Float).SetPrec(256).SetString(x.String()); ok {
			return number(f.Text('g', 70))
		}
		return number(x.String())
	case []any:
		for i := range x {
			x[i] = canon(x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = canon(x[k])
		}
	}
	return v
}

// number is a canonical JSON number, apart from any string.
type number string
