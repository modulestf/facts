package behaviour

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const sweepSchema = `{"format_version":"1.0","provider_schemas":{"registry.terraform.io/hashicorp/aws":{"resource_schemas":{
"aws_iam_policy":{"version":0,"block":{"attributes":{
  "name":{"type":"string","optional":true,"computed":true},"path":{"type":"string","optional":true},
  "policy":{"type":"string","required":true},"arn":{"type":"string","computed":true},
  "tags":{"type":["map","string"],"optional":true},"tags_all":{"type":["map","string"],"optional":true,"computed":true}}}},
"aws_ssm_activation":{"version":0,"block":{"attributes":{
  "iam_role":{"type":"string","required":true},"tags":{"type":["map","string"],"optional":true}}}},
"aws_sns_topic":{"version":0,"block":{"attributes":{
  "name":{"type":"string","optional":true},"tags":{"type":["map","string"],"optional":true}}}}}},
"registry.terraform.io/acme/aws":{"resource_schemas":{
"aws_iam_policy":{"version":0,"block":{"attributes":{"name":{"type":"string","optional":true},"policy":{"type":"string","required":true},
  "tags":{"type":["map","string"],"optional":true}}}}}}}}`

const sweepVars = `variable "tags" {
  type    = map(string)
  default = {}
}
variable "policy" {
  type = string
}
`

// policyBlock is an aws_iam_policy with a for_each, body lines added.
func policyBlock(lines string) string {
	return `resource "aws_iam_policy" "service" {
  for_each = toset(["a"])
  name     = each.key
  policy   = var.policy
` + lines + "}\n"
}

const addTags = "  tags = merge({ Name = \"${aws_iam_role.r[each.key].name}-${each.key}\" }, var.tags)\n"

// TestValueSweepSelection: an argument the change adds to a curated target
// selects L3 and L4 with the value cases of its type; every shape in which
// more than that argument could change the plan, or something reads it, and
// every target not curated, keeps L4 alone.
func TestValueSweepSelection(t *testing.T) {
	sch := writeJSON(t, "schema.json", sweepSchema)
	acme := "terraform {\n  required_providers {\n    aws = { source = \"acme/aws\" }\n  }\n}\n"
	arn := "resource \"aws_iam_policy_attachment\" \"a\" {\n  policy_arn = aws_iam_policy.service[\"a\"].arn\n  depends_on = [aws_iam_policy.service]\n}\n"
	tests := map[string]struct {
		base, head string            // main.tf after the variables
		files      map[string]string // other files at the head; base ones as "base:<path>"
		addr, attr string
		want       bool
	}{
		"merge over an instance reference": {base: policyBlock(""), head: policyBlock(addTags), want: true},
		"the variable alone":               {base: policyBlock(""), head: policyBlock("  tags = var.tags\n"), want: true},
		"a constant tag":                   {base: policyBlock(""), head: policyBlock("  tags = { a = \"b\" }\n"), want: true},
		"another attribute read":           {base: policyBlock("") + arn, head: policyBlock(addTags) + arn, want: true},
		"prevent_destroy": {base: policyBlock("  lifecycle {\n    prevent_destroy = true\n  }\n"),
			head: policyBlock(addTags + "  lifecycle {\n    prevent_destroy = true\n  }\n"), want: true},
		"two policies tagged": {base: policyBlock("") + strings.Replace(policyBlock(""), "service", "other", 1),
			head: policyBlock(addTags) + strings.Replace(policyBlock(addTags), "service", "other", 1), want: true},
		"an added optional variable": {base: policyBlock(""), head: policyBlock("  tags = var.extra\n"),
			files: map[string]string{"extra.tf": "variable \"extra\" {\n  type    = map(string)\n  default = {}\n}\n"}, want: true},

		"aws_ssm_activation.tags": {base: "resource \"aws_ssm_activation\" \"t\" {\n  iam_role = \"r\"\n}\n",
			head: "resource \"aws_ssm_activation\" \"t\" {\n  iam_role = \"r\"\n  tags = var.tags\n}\n", addr: "aws_ssm_activation.t"},
		"aws_iam_policy.path": {base: policyBlock(""), head: policyBlock("  path = var.policy\n"), attr: "path"},
		"a type not curated": {base: "resource \"aws_sns_topic\" \"t\" {\n  name = \"n\"\n}\n",
			head: "resource \"aws_sns_topic\" \"t\" {\n  name = \"n\"\n  tags = var.tags\n}\n", addr: "aws_sns_topic.t"},
		"another provider source": {base: acme + policyBlock(""), head: acme + policyBlock(addTags)},
		"ignore_changes names tags": {base: policyBlock("  lifecycle {\n    ignore_changes = [tags]\n  }\n"),
			head: policyBlock(addTags + "  lifecycle {\n    ignore_changes = [tags]\n  }\n")},
		"ignore_changes added with it": {base: policyBlock(""), head: policyBlock(addTags + "  lifecycle {\n    ignore_changes = [tags]\n  }\n")},
		"replace_triggered_by": {base: policyBlock("  lifecycle {\n    replace_triggered_by = [var.tags]\n  }\n"),
			head: policyBlock(addTags + "  lifecycle {\n    replace_triggered_by = [var.tags]\n  }\n")},
		"a precondition": {base: policyBlock("  lifecycle {\n    precondition {\n      condition     = true\n      error_message = \"x\"\n    }\n  }\n"),
			head: policyBlock(addTags + "  lifecycle {\n    precondition {\n      condition     = true\n      error_message = \"x\"\n    }\n  }\n")},
		"tags read by an output": {base: policyBlock("") + "output \"o\" {\n  value = aws_iam_policy.service[\"a\"].tags\n}\n",
			head: policyBlock(addTags) + "output \"o\" {\n  value = aws_iam_policy.service[\"a\"].tags\n}\n"},
		"tags_all read by a local": {base: policyBlock("") + "locals {\n  l = { for k in [\"a\"] : k => aws_iam_policy.service[k].tags_all }\n}\n",
			head: policyBlock(addTags) + "locals {\n  l = { for k in [\"a\"] : k => aws_iam_policy.service[k].tags_all }\n}\n"},
		"the resource read whole": {base: policyBlock("") + "output \"o\" {\n  value = aws_iam_policy.service\n}\n",
			head: policyBlock(addTags) + "output \"o\" {\n  value = aws_iam_policy.service\n}\n"},
		"the resource read whole by its alias": {base: policyBlock("") + "output \"o\" {\n  value = resource.aws_iam_policy.service[\"a\"]\n}\n",
			head: policyBlock(addTags) + "output \"o\" {\n  value = resource.aws_iam_policy.service[\"a\"]\n}\n"},
		"a splat of tags": {base: policyBlock("") + "output \"o\" {\n  value = values(aws_iam_policy.service)[*].tags\n}\n",
			head: policyBlock(addTags) + "output \"o\" {\n  value = values(aws_iam_policy.service)[*].tags\n}\n"},
		"a data source that depends on it": {base: policyBlock("") + "data \"aws_region\" \"r\" {\n  depends_on = [aws_iam_policy.service]\n}\n",
			head: policyBlock(addTags) + "data \"aws_region\" \"r\" {\n  depends_on = [aws_iam_policy.service]\n}\n"},
		"a read outside any block": {base: policyBlock(""), head: policyBlock(addTags),
			files: map[string]string{"base:x.tf": "x = aws_iam_policy.service.arn\n", "x.tf": "x = aws_iam_policy.service.arn\n"}},
		"for_each changed with it": {base: policyBlock(""), head: strings.Replace(policyBlock(addTags), `["a"]`, `["a", "b"]`, 1)},
		"count added with it": {base: "resource \"aws_iam_policy\" \"service\" {\n  policy = var.policy\n}\n",
			head: "resource \"aws_iam_policy\" \"service\" {\n  count  = 1\n  policy = var.policy\n  tags   = var.tags\n}\n"},
		"another attribute changed with it": {base: policyBlock(""), head: strings.Replace(policyBlock(addTags), "= each.key", "= \"x-${each.key}\"", 1)},
		"another attribute added with it":   {base: policyBlock(""), head: policyBlock(addTags + "  path = \"/x/\"\n")},
		"a local behind another attribute changed": {base: policyBlock("  path = local.p\n") + "locals {\n  p = \"/a/\"\n}\n",
			head: policyBlock("  path = local.p\n"+addTags) + "locals {\n  p = \"/b/\"\n}\n"},
		"a default changed elsewhere": {base: policyBlock("") + "variable \"z\" {\n  default = \"a\"\n}\n",
			head: policyBlock(addTags) + "variable \"z\" {\n  default = \"b\"\n}\n"},
		"a caller changed": {base: policyBlock(""), head: policyBlock(addTags),
			files: map[string]string{"base:modules/x/main.tf": "module \"r\" {\n  source = \"../..\"\n  policy = \"a\"\n}\n", "modules/x/main.tf": "module \"r\" {\n  source = \"../..\"\n  policy = \"b\"\n}\n"}},
		"an empty constant":     {base: policyBlock(""), head: policyBlock("  tags = {}\n")},
		"a null constant":       {base: policyBlock(""), head: policyBlock("  tags = null\n")},
		"a null element alone":  {base: policyBlock(""), head: policyBlock("  tags = { a = null }\n")},
		"a function of nothing": {base: policyBlock(""), head: policyBlock("  tags = merge({}, {})\n")},
		"a file not walked": {base: policyBlock(""), head: policyBlock(addTags),
			files: map[string]string{"base:x.tf.json": "{}", "x.tf.json": "{}"}},
		"tags changed, not added": {base: policyBlock("  tags = {}\n"), head: policyBlock(addTags)},
		"tags removed":            {base: policyBlock(addTags), head: policyBlock("")},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := map[string]string{"main.tf": sweepVars + tt.base}
			head := map[string]string{"main.tf": sweepVars + tt.head}
			for p, body := range tt.files {
				if b, ok := strings.CutPrefix(p, "base:"); ok {
					base[b] = body
				} else {
					head[p] = body
				}
			}
			addr, attr := tt.addr, tt.attr
			if addr == "" {
				addr = "aws_iam_policy.service"
			}
			if attr == "" {
				attr = "tags"
			}
			r := runPair(t, base, head, sch)
			got := atAttr(r, addr, attr)
			if len(got) != 1 {
				t.Fatalf("want one trigger at %s.%s, got %d of %v", addr, attr, len(got), categories(r))
			}
			if has := got[0].ValueSweep != nil; has != tt.want || slices.Contains(got[0].Levels, LevelL3) != tt.want {
				t.Fatalf("value sweep %v with levels %v, want %v", has, got[0].Levels, tt.want)
			}
			if !tt.want {
				return
			}
			if !slices.Equal(got[0].Levels, []string{LevelL3, LevelL4}) || got[0].ValueSweep.Type != "map(string)" {
				t.Errorf("levels %v, type %s", got[0].Levels, got[0].ValueSweep.Type)
			}
			var ids []string
			for _, c := range got[0].ValueSweep.Cases {
				ids = append(ids, c.ID)
			}
			if want := []string{"typical", "empty", "empty-element", "null-element", "unknown-element", "unknown"}; !slices.Equal(ids, want) {
				t.Errorf("cases %v, want %v", ids, want)
			}
		})
	}
	t.Run("no schema", func(t *testing.T) {
		t.Parallel()
		r := runPair(t, map[string]string{"main.tf": sweepVars + policyBlock("")}, map[string]string{"main.tf": sweepVars + policyBlock(addTags)}, "")
		for _, tr := range r.Triggers {
			if tr.ValueSweep != nil {
				t.Errorf("%s has a value sweep", tr.ID)
			}
		}
	})
}

// sweepObs is one observation of a value sweep.
func sweepObs(id, action string, in map[string]CaseInput) Observation {
	yes, no := true, false
	raws := map[string]json.RawMessage{}
	for k, v := range in {
		raws[k], _ = json.Marshal(v)
	}
	o := Observation{Case: id, Known: &yes, Inputs: raws, Action: &action, UnchangedVsPrior: &no, Value: json.RawMessage(`{"k":"a"}`)}
	if action == "no-op" {
		o.UnchangedVsPrior, o.Value = &yes, json.RawMessage("null")
	}
	return o
}

// sweepLadder is a record in which each case plans the action the pinned
// provider plans for aws_iam_policy.tags.
func sweepLadder(vs *ValueSweep) *Ladder {
	var base, head []Observation
	for _, c := range vs.Cases {
		action := "update"
		if slices.Contains([]string{"empty", "null-element"}, c.ID) {
			action = "no-op"
		}
		base = append(base, sweepObs(c.ID, "no-op", c.Inputs))
		head = append(head, sweepObs(c.ID, action, c.Inputs))
	}
	valid, sha := "valid", strings.Repeat("a", 64)
	return &Ladder{SchemaVersion: 1, Runs: []LadderRun{{TriggerID: "T-001", Level: LevelL3, State: "ran", Control: &valid,
		FixtureSHA256: &sha, Observations: &Observations{Base: base, Head: head}}},
		Coverage: Coverage{Class: "complete", Examples: []CoverageExample{{Dir: "examples/x", Head: "planned",
			Addresses: []string{"module.m.aws_iam_policy.service"}, Attributes: map[string][]string{"module.m.aws_iam_policy.service": {"tags"}},
			ModuleCalls: map[string]string{"m": "."}}}}}
}

// TestValueSweepEval: the observed actions decide the action claim, and the
// trigger needs them, its plan coverage and its claims.
func TestValueSweepEval(t *testing.T) {
	addr, attr, base, head := "aws_iam_policy.service", "tags", "null", "var.tags"
	action := func(rev, a string) Claim {
		return Claim{ClaimID: "C-1", PredicateType: PredPlanAction, Node: "T-001", Revision: rev, Action: a}
	}
	set := func(id, rev string, edit func(*Observation)) func(*Ladder) {
		return func(l *Ladder) {
			obs := l.Runs[0].Observations.Head
			if rev == "base" {
				obs = l.Runs[0].Observations.Base
			}
			for i := range obs {
				if obs[i].Case == id {
					edit(&obs[i])
				}
			}
		}
	}
	act := func(a string) func(*Observation) { return func(o *Observation) { o.Action = &a } }
	tests := map[string]struct {
		claims         []Claim
		edit           func(*Ladder)
		trigger, claim string
	}{
		"update":                      {claims: []Claim{action("head", "update")}, trigger: StateCovered, claim: StateVerified},
		"no claim":                    {trigger: StateCovered},
		"no-op at the base":           {claims: []Claim{action("base", "no-op")}, trigger: StateCovered, claim: StateVerified},
		"replace is refuted":          {claims: []Claim{action("head", "replace")}, trigger: StateRefuted, claim: StateRefuted},
		"no-op depends on the value":  {claims: []Claim{action("head", "no-op")}, trigger: StateUnverifiable, claim: StateUnverifiable},
		"a value claim is undecided":  {claims: []Claim{{ClaimID: "C-1", PredicateType: PredPlanUnknown, Node: "T-001", Revision: "head"}}, trigger: StateUnverifiable, claim: StateUnverifiable},
		"an observed replace refutes": {claims: []Claim{action("head", "update")}, edit: set("typical", "head", act("replace")), trigger: StateRefuted, claim: StateRefuted},
		"an unknown value replaces":   {claims: []Claim{action("head", "update")}, edit: set("unknown", "head", act("replace")), trigger: StateRefuted, claim: StateRefuted},
		"a replace with no claim":     {edit: set("typical", "head", act("replace")), trigger: StateUnverifiable},
		"a failed plan":               {claims: []Claim{action("head", "update")}, edit: set("unknown", "head", func(o *Observation) { y := true; o.Error = &y }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a no-op that lost the value": {claims: []Claim{action("head", "update")}, edit: set("typical", "head", act("no-op")), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a base that updates":         {claims: []Claim{action("head", "update")}, edit: set("typical", "base", act("update")), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a base that holds a value": {claims: []Claim{action("head", "update")}, edit: set("typical", "base", func(o *Observation) { o.Value = json.RawMessage(`{}`) }),
			trigger: StateUnverifiable, claim: StateUnverifiable},
		"a case missing at the head": {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) {
			o := l.Runs[0].Observations
			o.Head = slices.DeleteFunc(o.Head, func(o Observation) bool { return o.Case == "unknown" })
		}, trigger: StateUnverifiable, claim: StateUnverifiable},
		"no value updates": {edit: func(l *Ladder) { l.Runs[0].Observations.Head = l.Runs[0].Observations.Base }, trigger: StateUnverifiable},
		// Skills with no fixture for the target record an unverifiable run.
		"skills without the fixture": {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) {
			l.Runs[0].State, l.Runs[0].Control, l.Runs[0].FixtureSHA256 = "unverifiable", nil, nil
			l.Runs[0].Observations = &Observations{Base: []Observation{}, Head: []Observation{}}
		}, trigger: StateUnverifiable, claim: StateUnverifiable},
		"no run and no claim": {edit: func(l *Ladder) { l.Runs = nil }, trigger: StateUnverifiable},
		"no plan coverage":    {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) { l.Coverage.Examples = nil }, trigger: StateUnverifiable, claim: StateVerified},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			vs := newValueSweep("map(string)")
			tr := Trigger{ID: "T-001", File: "main.tf", Category: CatUnclassified, ChangeKind: KindAdded, Address: &addr, Attribute: &attr,
				BaseExpr: &base, HeadExpr: &head, BaseAbsent: true, Levels: []string{LevelL3, LevelL4}, ValueSweep: vs}
			l := sweepLadder(vs)
			if tt.edit != nil {
				tt.edit(l)
			}
			r := Evaluate(&Report{SchemaVersion: 1, Triggers: []Trigger{tr}}, l, tt.claims, nil)
			if got := r.Triggers[0]; got.State != tt.trigger || got.Complete != nil || got.Outstanding != nil {
				t.Errorf("trigger %+v, want %s and no sweep differences", got, tt.trigger)
			}
			if tt.claim != "" && r.Claims[0].State != tt.claim {
				t.Errorf("claim %+v, want %s", r.Claims[0], tt.claim)
			}
		})
	}
}

// TestValueSweepReport: a report whose value sweep selects no L3, has no
// null base or names another input is refused.
func TestValueSweepReport(t *testing.T) {
	r := runPair(t, map[string]string{"main.tf": sweepVars + policyBlock("")}, map[string]string{"main.tf": sweepVars + policyBlock(addTags)},
		writeJSON(t, "schema.json", sweepSchema))
	for name, edit := range map[string]func(*Trigger){
		"":         func(*Trigger) {},
		"no L3":    func(tr *Trigger) { tr.Levels = []string{LevelL4} },
		"no null":  func(tr *Trigger) { tr.BaseAbsent = false },
		"any type": func(tr *Trigger) { tr.ValueSweep = &ValueSweep{Type: "any", Cases: tr.ValueSweep.Cases} },
		"input name": func(tr *Trigger) {
			tr.ValueSweep = &ValueSweep{Type: "map(string)", Cases: []Case{{ID: "x", Inputs: map[string]CaseInput{"y": {Null: true}}}}}
		},
	} {
		c := *r
		c.Triggers = slices.Clone(r.Triggers)
		edit(&c.Triggers[0])
		if _, err := ReadBehaviour(writeJSON(t, "b.json", string(mustJSON(t, c)))); (err == nil) != (name == "") {
			t.Errorf("%q: %v", name, err)
		}
	}
}

// TestValueSweepCurated pins the curated targets: each was measured with the
// pinned provider, and a type whose argument replaces must never be one.
func TestValueSweepCurated(t *testing.T) {
	for target, want := range map[[2]string]string{
		{"aws_iam_policy", "tags"}: "map(string)", {"aws_iam_policy", "path"}: "", {"aws_iam_policy", "tags_all"}: "",
		{"aws_ssm_activation", "tags"}: "", {"aws_db_instance", "tags"}: "", {"aws_rds_cluster", "tags"}: "",
	} {
		if typ, ok := ValueSweepType(target[0], target[1]); typ != want || ok != (want != "") {
			t.Errorf("%v: %q %v", target, typ, ok)
		}
	}
}
