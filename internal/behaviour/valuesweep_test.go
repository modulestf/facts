package behaviour

import (
	"crypto/sha256"
	"encoding/hex"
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
  name     = "${aws_iam_role.r[each.key].name}-${each.key}"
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
		"a merge of a literal map":         {base: policyBlock(""), head: policyBlock("  tags = merge({ a = \"b\" })\n"), want: true},
		"a merge of the variable first":    {base: policyBlock(""), head: policyBlock("  tags = merge(var.tags, { \"a\" = \"${each.key}\" })\n"), want: true},
		"a constant map alone":             {base: policyBlock(""), head: policyBlock("  tags = { a = \"b\" }\n")},
		"another attribute read":           {base: policyBlock("") + arn, head: policyBlock(addTags) + arn, want: true},
		"prevent_destroy": {base: policyBlock("  lifecycle {\n    prevent_destroy = true\n  }\n"),
			head: policyBlock(addTags + "  lifecycle {\n    prevent_destroy = true\n  }\n"), want: true},
		"two policies tagged": {base: policyBlock("") + strings.Replace(policyBlock(""), "service", "other", 1),
			head: policyBlock(addTags) + strings.Replace(policyBlock(addTags), "service", "other", 1), want: true},
		"a variable the change adds": {base: policyBlock(""), head: policyBlock("  tags = var.extra\n"),
			files: map[string]string{"extra.tf": "variable \"extra\" {\n  type    = map(string)\n  default = {}\n}\n"}},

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
		"an attribute past a literal index":            {base: policyBlock("") + "output \"o\" {\n  value = resource.aws_iam_policy.service[\"a\"].arn\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = resource.aws_iam_policy.service[\"a\"].arn\n}\n", want: true},
		"an attribute past a splat":                    {base: policyBlock("") + "output \"o\" {\n  value = aws_iam_policy.service[*].arn\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = aws_iam_policy.service[*].arn\n}\n"},
		"an attribute past a legacy splat":             {base: policyBlock("") + "output \"o\" {\n  value = aws_iam_policy.service.*.arn\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = aws_iam_policy.service.*.arn\n}\n"},
		"an attribute past a computed index":           {base: policyBlock("") + "output \"o\" {\n  value = aws_iam_policy.service[var.policy].arn\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = aws_iam_policy.service[var.policy].arn\n}\n"},
		"an index key that spells another attribute":   {base: policyBlock("") + "output \"o\" {\n  value = aws_iam_policy.service[\"a].arn\"].tags\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = aws_iam_policy.service[\"a].arn\"].tags\n}\n"},
		"a computed key that spells another attribute": {base: policyBlock("") + "output \"o\" {\n  value = aws_iam_policy.service[\"${var.policy}].arn\"].tags\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = aws_iam_policy.service[\"${var.policy}].arn\"].tags\n}\n"},
		"a comment that spells another attribute":      {base: policyBlock("") + "output \"o\" {\n  value = (aws_iam_policy.service /* .arn */ [\"a\"].tags)\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = (aws_iam_policy.service /* .arn */ [\"a\"].tags)\n}\n"},
		"tags past a splat":                            {base: policyBlock("") + "output \"o\" {\n  value = aws_iam_policy.service[*].tags\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = aws_iam_policy.service[*].tags\n}\n"},
		"tags_all past a computed index":               {base: policyBlock("") + "output \"o\" {\n  value = aws_iam_policy.service[var.policy].tags_all\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = aws_iam_policy.service[var.policy].tags_all\n}\n"},
		"an attribute read by index":                   {base: policyBlock("") + "output \"o\" {\n  value = aws_iam_policy.service[\"a\"][\"tags\"]\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = aws_iam_policy.service[\"a\"][\"tags\"]\n}\n"},
		"the resource in parentheses":                  {base: policyBlock("") + "output \"o\" {\n  value = (aws_iam_policy.service)[\"a\"].arn\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = (aws_iam_policy.service)[\"a\"].arn\n}\n"},
		"a for over the resource":                      {base: policyBlock("") + "output \"o\" {\n  value = [for p in aws_iam_policy.service : p.tags]\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = [for p in aws_iam_policy.service : p.tags]\n}\n"},
		"two splats":                                   {base: policyBlock("") + "output \"o\" {\n  value = aws_iam_policy.service[*][*].arn\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = aws_iam_policy.service[*][*].arn\n}\n"},
		"an attribute of the instance of each.key":     {base: policyBlock("") + "resource \"aws_iam_policy_attachment\" \"a\" {\n  for_each   = toset([\"a\"])\n  policy_arn = aws_iam_policy.service[each.key].arn\n}\n", head: policyBlock(addTags) + "resource \"aws_iam_policy_attachment\" \"a\" {\n  for_each   = toset([\"a\"])\n  policy_arn = aws_iam_policy.service[each.key].arn\n}\n", want: true},
		"an attribute of the instance of each.value":   {base: policyBlock("") + "resource \"aws_iam_policy_attachment\" \"a\" {\n  for_each   = toset([\"a\"])\n  policy_arn = aws_iam_policy.service[each.value].arn\n}\n", head: policyBlock(addTags) + "resource \"aws_iam_policy_attachment\" \"a\" {\n  for_each   = toset([\"a\"])\n  policy_arn = aws_iam_policy.service[each.value].arn\n}\n"},
		"tags of the instance of each.key":             {base: policyBlock("") + "resource \"aws_iam_policy_attachment\" \"a\" {\n  for_each   = toset([\"a\"])\n  policy_arn = aws_iam_policy.service[each.key].tags\n}\n", head: policyBlock(addTags) + "resource \"aws_iam_policy_attachment\" \"a\" {\n  for_each   = toset([\"a\"])\n  policy_arn = aws_iam_policy.service[each.key].tags\n}\n"},
		"an attribute of one instance":                 {base: "resource \"aws_iam_policy\" \"service\" {\n  policy = var.policy\n}\noutput \"o\" {\n  value = aws_iam_policy.service.arn\n}\n", head: "resource \"aws_iam_policy\" \"service\" {\n  policy = var.policy\n  tags = var.tags\n}\noutput \"o\" {\n  value = aws_iam_policy.service.arn\n}\n", want: true},
		"tags of an instance past a splat":             {base: policyBlock("") + "output \"o\" {\n  value = aws_iam_policy.service[*].a.tags\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = aws_iam_policy.service[*].a.tags\n}\n"},
		"an instance by name":                          {base: policyBlock("") + "output \"o\" {\n  value = aws_iam_policy.service.a.tags\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = aws_iam_policy.service.a.tags\n}\n"},
		"an attribute with no instance":                {base: policyBlock("") + "output \"o\" {\n  value = aws_iam_policy.service.arn\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = aws_iam_policy.service.arn\n}\n"},
		"a dynamic index of one instance":              {base: "resource \"aws_iam_policy\" \"service\" {\n  policy = var.policy\n}\noutput \"o\" {\n  value = aws_iam_policy.service[var.policy].a\n}\n", head: "resource \"aws_iam_policy\" \"service\" {\n  policy = var.policy\n  tags = var.tags\n}\noutput \"o\" {\n  value = aws_iam_policy.service[var.policy].a\n}\n"},
		"a literal index of one instance":              {base: "resource \"aws_iam_policy\" \"service\" {\n  policy = var.policy\n}\noutput \"o\" {\n  value = aws_iam_policy.service[\"tags\"].a\n}\n", head: "resource \"aws_iam_policy\" \"service\" {\n  policy = var.policy\n  tags = var.tags\n}\noutput \"o\" {\n  value = aws_iam_policy.service[\"tags\"].a\n}\n"},
		"each.key on one instance":                     {base: "resource \"aws_iam_policy\" \"service\" {\n  policy = var.policy\n}\noutput \"o\" {\n  value = aws_iam_policy.service[each.key].arn\n}\n", head: "resource \"aws_iam_policy\" \"service\" {\n  policy = var.policy\n  tags = var.tags\n}\noutput \"o\" {\n  value = aws_iam_policy.service[each.key].arn\n}\n"},
		"a computed key":                               {base: policyBlock("") + "output \"o\" {\n  value = aws_iam_policy.service[\"${each.key}\"].arn\n}\n", head: policyBlock(addTags) + "output \"o\" {\n  value = aws_iam_policy.service[\"${each.key}\"].arn\n}\n"},
		"tags_all set beside it":                       {base: policyBlock("  tags_all = var.tags\n"), head: policyBlock(addTags + "  tags_all = var.tags\n")},
		"a conditional over the variable":              {base: policyBlock(""), head: policyBlock("  tags = var.policy != \"\" ? var.tags : {}\n")},
		"a data source":                                {base: "data \"aws_iam_policy\" \"service\" {\n  name = \"a\"\n}\n", head: "data \"aws_iam_policy\" \"service\" {\n  name = \"a\"\n  tags = var.tags\n}\n", addr: "data.aws_iam_policy.service"},
		"for_each changed with it":                     {base: policyBlock(""), head: strings.Replace(policyBlock(addTags), `["a"]`, `["a", "b"]`, 1)},
		"count added with it": {base: "resource \"aws_iam_policy\" \"service\" {\n  policy = var.policy\n}\n",
			head: "resource \"aws_iam_policy\" \"service\" {\n  count  = 1\n  policy = var.policy\n  tags   = var.tags\n}\n"},
		"another attribute changed with it": {base: policyBlock(""), head: strings.Replace(policyBlock(addTags), "= \"${aws", "= \"x-${aws", 1)},
		"another attribute added with it":   {base: policyBlock(""), head: policyBlock(addTags + "  path = \"/x/\"\n")},
		"a local behind another attribute changed": {base: policyBlock("  path = local.p\n") + "locals {\n  p = \"/a/\"\n}\n",
			head: policyBlock("  path = local.p\n"+addTags) + "locals {\n  p = \"/b/\"\n}\n"},
		"a default changed elsewhere": {base: policyBlock("") + "variable \"z\" {\n  default = \"a\"\n}\n",
			head: policyBlock(addTags) + "variable \"z\" {\n  default = \"b\"\n}\n"},
		"a caller changed": {base: policyBlock(""), head: policyBlock(addTags),
			files: map[string]string{"base:modules/x/main.tf": "module \"r\" {\n  source = \"../..\"\n  policy = \"a\"\n}\n", "modules/x/main.tf": "module \"r\" {\n  source = \"../..\"\n  policy = \"b\"\n}\n"}},
		"a for over the variable":           {base: policyBlock(""), head: policyBlock("  tags = merge({ Name = \"foo\" }, { for k, v in var.tags : k => v })\n")},
		"an undeclared variable":            {base: policyBlock(""), head: policyBlock("  tags = var.missing\n")},
		"an undeclared variable in a merge": {base: policyBlock(""), head: policyBlock("  tags = merge({ a = \"b\" }, var.missing)\n")},
		"a string variable":                 {base: policyBlock(""), head: policyBlock("  tags = var.policy\n")},
		"a string variable in a merge":      {base: policyBlock(""), head: policyBlock("  tags = merge({ a = \"b\" }, var.policy)\n")},
		"an index of the variable":          {base: policyBlock(""), head: policyBlock("  tags = var.tags[\"a\"]\n")},
		"an expanded merge":                 {base: policyBlock(""), head: policyBlock("  tags = merge([var.tags]...)\n")},
		"a conditional as a value":          {base: policyBlock(""), head: policyBlock("  tags = merge({ a = var.policy != \"\" ? \"x\" : \"y\" }, var.tags)\n")},
		"a variable as a value":             {base: policyBlock(""), head: policyBlock("  tags = merge({ a = var.policy }, var.tags)\n")},
		"a list as a value":                 {base: policyBlock(""), head: policyBlock("  tags = merge({ a = [\"b\"] }, var.tags)\n")},
		"a null as a value":                 {base: policyBlock(""), head: policyBlock("  tags = merge({ a = \"${null}\" }, var.tags)\n")},
		"a computed map key":                {base: policyBlock(""), head: policyBlock("  tags = merge({ (var.policy) = \"b\" }, var.tags)\n")},
		"a name no base argument reads":     {base: policyBlock(""), head: policyBlock("  tags = merge({ a = \"${aws_iam_role.other[each.key].name}\" }, var.tags)\n")},
		"another attribute of the role":     {base: policyBlock(""), head: policyBlock("  tags = merge({ a = \"${aws_iam_role.r[each.key].arn}\" }, var.tags)\n")},
		"each.value in a name":              {base: policyBlock(""), head: policyBlock("  tags = merge({ a = \"${each.value}\" }, var.tags)\n")},
		"another function":                  {base: policyBlock(""), head: policyBlock("  tags = tomap(var.tags)\n")},
		"a local":                           {base: policyBlock(""), head: policyBlock("  tags = local.tags\n")},
		"an empty constant":                 {base: policyBlock(""), head: policyBlock("  tags = {}\n")},
		"a null constant":                   {base: policyBlock(""), head: policyBlock("  tags = null\n")},
		"a null element alone":              {base: policyBlock(""), head: policyBlock("  tags = { a = null }\n")},
		"a function of nothing":             {base: policyBlock(""), head: policyBlock("  tags = merge({}, {})\n")},
		"a file not walked": {base: policyBlock(""), head: policyBlock(addTags),
			files: map[string]string{"base:x.tf.json": "{}", "x.tf.json": "{}"}},
		"each.key without a for_each": {base: "resource \"aws_iam_policy\" \"service\" {\n  policy = var.policy\n}\n",
			head: "resource \"aws_iam_policy\" \"service\" {\n  policy = var.policy\n  tags = merge({ a = \"${each.key}\" }, var.tags)\n}\n"},
		"an ephemeral variable": {base: policyBlock("") + "variable \"e\" {\n  type = map(string)\n  ephemeral = true\n}\n",
			head: policyBlock("  tags = var.e\n") + "variable \"e\" {\n  type = map(string)\n  ephemeral = true\n}\n"},
		"a list variable": {base: policyBlock("") + "variable \"e\" {\n  type = map(list(string))\n}\n",
			head: policyBlock("  tags = var.e\n") + "variable \"e\" {\n  type = map(list(string))\n}\n"},
		"an untyped variable":     {base: policyBlock("") + "variable \"e\" {}\n", head: policyBlock("  tags = var.e\n") + "variable \"e\" {}\n"},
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
			if !tt.want {
				for _, tr := range r.Triggers {
					if tr.ValueSweep != nil {
						t.Errorf("%s at %s has a value sweep", tr.ID, str(tr.Address))
					}
				}
				if len(got) == 0 {
					t.Errorf("no trigger at %s.%s of %v", addr, attr, categories(r))
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("want one trigger at %s.%s, got %d of %v", addr, attr, len(got), categories(r))
			}
			if has := got[0].ValueSweep != nil; has != tt.want || slices.Contains(got[0].Levels, LevelL3) != tt.want {
				t.Fatalf("value sweep %v with levels %v, want %v", has, got[0].Levels, tt.want)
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

// sweepLadder is the record of the plans the pinned provider makes for
// aws_iam_policy.tags.
func sweepLadder(vs *ValueSweep) *Ladder {
	yes, no, noop, update, length := true, false, "no-op", "update", int64(1)
	var base, head []Observation
	for _, c := range vs.Cases {
		raws := map[string]json.RawMessage{}
		for k, v := range c.Inputs {
			raws[k], _ = json.Marshal(v)
		}
		in := c.Inputs["value"]
		unset := Observation{Case: c.ID, Known: &yes, WhollyUnknown: &no, UnknownMask: json.RawMessage("false"), Inputs: raws, Action: &noop,
			UnchangedVsPrior: &yes, Value: json.RawMessage("null")}
		o := unset
		switch {
		case in.Unknown || in.UnknownElements != nil:
			unset.UnknownInputs = []string{"value"}
			o = Observation{Case: c.ID, Known: &no, WhollyUnknown: &yes, UnknownInputs: []string{"value"}, Inputs: raws, Action: &update, UnknownMask: json.RawMessage("true")}
		case c.ID != "empty" && c.ID != "null-element":
			o = Observation{Case: c.ID, Known: &yes, WhollyUnknown: &no, UnknownMask: json.RawMessage("false"), Length: &length, Inputs: raws, Action: &update,
				UnchangedVsPrior: &no, Value: in.Value}
		}
		base, head = append(base, unset), append(head, o)
	}
	valid, tree := "valid", strings.Repeat("a", 64)
	sum := sha256.Sum256([]byte("base:" + tree + "\nhead:" + tree + "\n"))
	sha := hex.EncodeToString(sum[:])
	fx := json.RawMessage(`{"library":"aws_iam_policy/aws-6.70.0","base_tree_sha256":"` + tree + `","head_tree_sha256":"` + tree +
		`","prior_sha256":"` + tree + `","control":{"case":"control","action":"no-op","baseline":true}}`)
	return &Ladder{SchemaVersion: 1, Pins: []Pin{{Source: awsSource, Version: "6.70.0", SHA256: tree}},
		Runs: []LadderRun{{TriggerID: "T-001", Level: LevelL3, State: "ran", Control: &valid,
			FixtureSHA256: &sha, Observations: &Observations{Base: base, Head: head, Fixture: fx}}},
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
	fixture := func(old, repl string) func(*Ladder) {
		return func(l *Ladder) {
			o := l.Runs[0].Observations
			o.Fixture = json.RawMessage(strings.Replace(string(o.Fixture), old, repl, 1))
		}
	}
	atL4 := func(a string) func(*Ladder) {
		return func(l *Ladder) {
			o := l.Runs[0].Observations.Head[0]
			o.Action = &a
			l.Runs = append(l.Runs, LadderRun{TriggerID: "T-001", Level: LevelL4, State: "ran", Control: l.Runs[0].Control,
				Observations: &Observations{Base: []Observation{}, Head: []Observation{o}}})
		}
	}
	tests := map[string]struct {
		claims         []Claim
		edit           func(*Ladder)
		trigger, claim string
	}{
		"update":                      {claims: []Claim{action("head", "update")}, trigger: StateCovered, claim: StateVerified},
		"no claim":                    {trigger: StateCovered},
		"no-op at the base":           {claims: []Claim{action("base", "no-op")}, trigger: StateCovered, claim: StateVerified},
		"replace is refuted":          {claims: []Claim{action("head", "replace")}, trigger: StateRefuted, claim: StateRefuted},
		"no-op with a replacement":    {claims: []Claim{action("head", "no-op")}, edit: set("typical", "head", act("replace")), trigger: StateRefuted, claim: StateRefuted},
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
		"another provider version":     {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) { l.Pins[0].Version = "6.71.0" }, trigger: StateUnverifiable, claim: StateUnverifiable},
		"no pin":                       {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) { l.Pins = nil }, trigger: StateUnverifiable, claim: StateUnverifiable},
		"a second pin of the provider": {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) { l.Pins = append(l.Pins, l.Pins[0]) }, trigger: StateUnverifiable, claim: StateUnverifiable},
		"another provider alone":       {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) { l.Pins[0].Source = "registry.terraform.io/acme/aws" }, trigger: StateUnverifiable, claim: StateUnverifiable},
		"another fixture": {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) {
			o := l.Runs[0].Observations
			o.Fixture = json.RawMessage(strings.Replace(string(o.Fixture), "aws_iam_policy", "aws_db_instance", 1))
		}, trigger: StateUnverifiable, claim: StateUnverifiable},
		"no fixture record":                     {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) { l.Runs[0].Observations.Fixture = nil }, trigger: StateUnverifiable, claim: StateUnverifiable},
		"a hash of other trees":                 {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) { h := strings.Repeat("b", 64); l.Runs[0].FixtureSHA256 = &h }, trigger: StateUnverifiable, claim: StateUnverifiable},
		"two runs":                              {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) { l.Runs = append(l.Runs, l.Runs[0]) }, trigger: StateUnverifiable, claim: StateUnverifiable},
		"a second run that is unverifiable":     {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) { r := l.Runs[0]; r.State = "unverifiable"; l.Runs = append(l.Runs, r) }, trigger: StateUnverifiable, claim: StateUnverifiable},
		"a sensitive update":                    {claims: []Claim{action("head", "update")}, edit: set("typical", "head", func(o *Observation) { o.Sensitive = true }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a redacted update":                     {claims: []Claim{action("head", "update")}, edit: set("typical", "head", func(o *Observation) { o.Redacted = true }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an update with an unknown value":       {claims: []Claim{action("head", "update")}, edit: set("typical", "head", func(o *Observation) { n := false; o.Known = &n }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an update that equals the prior":       {claims: []Claim{action("head", "update")}, edit: set("typical", "head", func(o *Observation) { y := true; o.UnchangedVsPrior = &y }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an update to another value":            {claims: []Claim{action("head", "update")}, edit: set("typical", "head", func(o *Observation) { o.Value = json.RawMessage(`{"k":"b"}`) }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an update with no value":               {claims: []Claim{action("head", "update")}, edit: set("typical", "head", func(o *Observation) { o.Value = nil }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an unknown case that is known":         {claims: []Claim{action("head", "update")}, edit: set("unknown", "head", func(o *Observation) { y := true; o.Known = &y }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an unknown case with no unknown input": {claims: []Claim{action("head", "update")}, edit: set("unknown", "head", func(o *Observation) { o.UnknownInputs = nil }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an unknown case that plans nothing":    {claims: []Claim{action("head", "update")}, edit: set("unknown", "head", act("no-op")), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an empty map that updates":             {claims: []Claim{action("head", "update")}, edit: set("empty", "head", act("update")), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a sensitive base":                      {claims: []Claim{action("head", "update")}, edit: set("typical", "base", func(o *Observation) { o.Sensitive = true }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"no tree hashes": {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) {
			o := l.Runs[0].Observations
			o.Fixture = json.RawMessage(`{"library":"aws_iam_policy/aws-6.70.0","prior_sha256":"` + strings.Repeat("a", 64) + `","control":{"case":"control","action":"no-op","baseline":true}}`)
			sum := sha256.Sum256([]byte("base:\nhead:\n"))
			h := hex.EncodeToString(sum[:])
			l.Runs[0].FixtureSHA256 = &h
		}, trigger: StateUnverifiable, claim: StateUnverifiable},
		"no prior state hash":                  {claims: []Claim{action("head", "update")}, edit: fixture("\"prior_sha256\"", "\"x\""), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a control off its baseline":           {claims: []Claim{action("head", "update")}, edit: fixture("\"baseline\":true", "\"baseline\":false"), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a control that replaces":              {claims: []Claim{action("head", "update")}, edit: fixture("\"action\":\"no-op\"", "\"action\":\"replace\""), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a control that updates":               {claims: []Claim{action("head", "update")}, edit: fixture("\"action\":\"no-op\"", "\"action\":\"update\""), trigger: StateUnverifiable, claim: StateUnverifiable},
		"another control case":                 {claims: []Claim{action("head", "update")}, edit: fixture("\"case\":\"control\"", "\"case\":\"typical\""), trigger: StateUnverifiable, claim: StateUnverifiable},
		"no control":                           {claims: []Claim{action("head", "update")}, edit: fixture("\"control\":{", "\"x\":{"), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an unknown value with no mask":        {claims: []Claim{action("head", "update")}, edit: set("unknown", "head", func(o *Observation) { o.UnknownMask = nil }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an unknown value with a known mask":   {claims: []Claim{action("head", "update")}, edit: set("unknown", "head", func(o *Observation) { o.UnknownMask = json.RawMessage("false") }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an unknown value with a partial mask": {claims: []Claim{action("head", "update")}, edit: set("unknown-element", "head", func(o *Observation) { o.UnknownMask = json.RawMessage(`{"k":true}`) }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an unknown value not wholly unknown":  {claims: []Claim{action("head", "update")}, edit: set("unknown", "head", func(o *Observation) { n := false; o.WhollyUnknown = &n }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an unknown value that holds one":      {claims: []Claim{action("head", "update")}, edit: set("unknown", "head", func(o *Observation) { o.Value = json.RawMessage("null") }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an unknown value with a length":       {claims: []Claim{action("head", "update")}, edit: set("unknown", "head", func(o *Observation) { n := int64(1); o.Length = &n }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an unknown value unchanged":           {claims: []Claim{action("head", "update")}, edit: set("unknown", "head", func(o *Observation) { y := true; o.UnchangedVsPrior = &y }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a known value marked unknown":         {claims: []Claim{action("head", "update")}, edit: set("typical", "head", func(o *Observation) { o.UnknownMask = json.RawMessage("true") }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a known value wholly unknown":         {claims: []Claim{action("head", "update")}, edit: set("typical", "head", func(o *Observation) { y := true; o.WhollyUnknown = &y }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a known value with no mask":           {claims: []Claim{action("head", "update")}, edit: set("typical", "head", func(o *Observation) { o.UnknownMask = nil }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a known value of another length":      {claims: []Claim{action("head", "update")}, edit: set("typical", "head", func(o *Observation) { n := int64(2); o.Length = &n }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a known value from an unknown input":  {claims: []Claim{action("head", "update")}, edit: set("typical", "head", func(o *Observation) { o.UnknownInputs = []string{"value"} }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"an empty map marked unknown":          {claims: []Claim{action("head", "update")}, edit: set("empty", "head", func(o *Observation) { o.UnknownMask = json.RawMessage("true") }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a base marked unknown":                {claims: []Claim{action("head", "update")}, edit: set("typical", "base", func(o *Observation) { o.UnknownMask = json.RawMessage("true") }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a case under another id":              {claims: []Claim{action("head", "update")}, edit: set("typical", "head", func(o *Observation) { o.Case = "other" }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"cases out of order":                   {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) { h := l.Runs[0].Observations.Head; h[0], h[1] = h[1], h[0] }, trigger: StateUnverifiable, claim: StateUnverifiable},
		"an extra case": {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) {
			o := l.Runs[0].Observations
			e := o.Head[0]
			e.Case = "more"
			o.Head = append(o.Head, e)
		}, trigger: StateUnverifiable, claim: StateUnverifiable},
		"an extra case at the base": {claims: []Claim{action("head", "update")}, edit: func(l *Ladder) {
			o := l.Runs[0].Observations
			e := o.Base[0]
			e.Case = "more"
			o.Base = append(o.Base, e)
		}, trigger: StateUnverifiable, claim: StateUnverifiable},
		"other inputs":                      {claims: []Claim{action("head", "update")}, edit: set("typical", "head", func(o *Observation) { o.Inputs = nil }), trigger: StateUnverifiable, claim: StateUnverifiable},
		"a replacement at L4":               {claims: []Claim{action("head", "update")}, edit: atL4("replace"), trigger: StateRefuted, claim: StateRefuted},
		"a replacement at L4 with no claim": {edit: atL4("replace"), trigger: StateUnverifiable},
		"an update at L4 too":               {claims: []Claim{action("head", "update")}, edit: atL4("update"), trigger: StateCovered, claim: StateVerified},
		"no value updates":                  {edit: func(l *Ladder) { l.Runs[0].Observations.Head = l.Runs[0].Observations.Base }, trigger: StateUnverifiable},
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
		"":            func(*Trigger) {},
		"no L3":       func(tr *Trigger) { tr.Levels = []string{LevelL4} },
		"no null":     func(tr *Trigger) { tr.BaseAbsent = false },
		"any type":    func(tr *Trigger) { tr.ValueSweep = &ValueSweep{Type: "any", Cases: tr.ValueSweep.Cases} },
		"other cases": func(tr *Trigger) { tr.ValueSweep = &ValueSweep{Type: "map(string)", Cases: tr.ValueSweep.Cases[:1]} },
		"case order": func(tr *Trigger) {
			cs := slices.Clone(tr.ValueSweep.Cases)
			slices.Reverse(cs)
			tr.ValueSweep = &ValueSweep{Type: "map(string)", Cases: cs}
		},
		"other type":   func(tr *Trigger) { a := "aws_ssm_activation.t"; tr.Address = &a },
		"other target": func(tr *Trigger) { a := "path"; tr.Attribute = &a },
		"extra level":  func(tr *Trigger) { tr.Levels = []string{LevelL1, LevelL3, LevelL4} },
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

// TestClaimLevels: a run at a level the trigger does not select supports no
// claim of it; it may still contradict one.
func TestClaimLevels(t *testing.T) {
	for a, want := range map[string]string{"update": StateUnverifiable, "replace": StateRefuted} {
		l := sweepLadder(newValueSweep("map(string)"))
		tr := Trigger{ID: "T-001", File: "main.tf", Category: CatUnclassified, Levels: []string{LevelL4}}
		c := Claim{ClaimID: "C-1", PredicateType: PredPlanAction, Node: "T-001", Revision: "head", Action: a}
		l.Runs[0].Observations.Head = l.Runs[0].Observations.Head[:1]
		if r := Evaluate(&Report{SchemaVersion: 1, Triggers: []Trigger{tr}}, l, []Claim{c}, nil); r.Claims[0].State != want {
			t.Errorf("%s: %+v", a, r.Claims[0])
		}
	}
}

// TestValueSweepSealedExample: a change in an example nothing else calls does
// not reach the module, so its sweep stays; it can reach the blocks of the
// example itself, so none there is swept.
func TestValueSweepSealedExample(t *testing.T) {
	sch := writeJSON(t, "schema.json", sweepSchema)
	ex := "examples/zebra/main.tf"
	local := func(p string) string { return "locals {\n  p = \"" + p + "\"\n}\n" }
	run := func(baseRoot, headRoot, baseEx, headEx string) []string {
		t.Helper()
		r := runPair(t, map[string]string{"main.tf": sweepVars + baseRoot, ex: sweepVars + baseEx},
			map[string]string{"main.tf": sweepVars + headRoot, ex: sweepVars + headEx}, sch)
		var files []string
		for _, tr := range r.Triggers {
			if tr.ValueSweep != nil {
				files = append(files, tr.File)
			}
		}
		return files
	}
	path := "  path = local.p\n"
	if got := run(policyBlock(""), policyBlock(addTags), local("/a/"), local("/b/")); !slices.Equal(got, []string{"main.tf"}) {
		t.Errorf("a change in the example beside the module's: sweeps in %v", got)
	}
	if got := run("", "", policyBlock(path)+local("/a/"), policyBlock(path+addTags)+local("/a/")); !slices.Equal(got, []string{ex}) {
		t.Errorf("the argument alone in the example: sweeps in %v", got)
	}
	if got := run("", "", policyBlock(path)+local("/a/"), policyBlock(path+addTags)+local("/b/")); got != nil {
		t.Errorf("a local behind path changed in the example: sweeps in %v", got)
	}
}
