package behaviour

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Case is one required case of a trigger's L1 sweep: a value for every
// input, so the evaluation sees the same inputs at base and head.
type Case struct {
	ID     string               `json:"id"`
	Inputs map[string]CaseInput `json:"inputs"`
}

// CaseInput is the value of one input in a case. Exactly one of Value,
// Unknown, Null and Omitted is set. An input is a variable by name, or a
// contextual reference by its text in contextual_ref_details.
type CaseInput struct {
	// Value is a known value of the input's type. With UnknownElements set,
	// those elements of it are unknown and hold null here.
	Value json.RawMessage `json:"value"`
	// Unknown is a wholly unknown value of the input's type.
	Unknown bool `json:"unknown"`
	Null    bool `json:"null"`
	// Omitted leaves a variable unset, so its default at each revision
	// applies; only for the variable a default change is about.
	Omitted bool `json:"omitted"`
	// UnknownElements are the list indexes or map keys of Value that are
	// unknown.
	UnknownElements []json.RawMessage `json:"unknown_elements,omitempty"`
}

// caseInput is one input with its states, the first being its typical one.
type caseInput struct {
	name   string
	states []caseState
	// extra are the order states of a list or set: two distinct elements
	// and a duplicate. They join the combination when it fits the cap.
	extra []caseState
}

type caseState struct {
	label string
	in    CaseInput
}

var caseIDBad = regexp.MustCompile(`[^A-Za-z0-9_.:-]`)

// buildableRef is the shape of a resource or data source reference the L1
// fixture builder stands in for: one attribute of the block, its instances
// by a splat, an index or a legacy splat. It must equal resourceRef in
// internal/fixture, which a test holds it to. A whole-resource reference,
// a nested attribute or a key index has no stand-in.
var buildableRef = regexp.MustCompile(`\A(?:data\.)?[a-z][a-z0-9_]*\.[A-Za-z_][A-Za-z0-9_-]*(\[\*\]|\[[0-9]+\]|\.\*)?\.([A-Za-z_][A-Za-z0-9_]*)\z`)

// maxBuildableRefBytes is the fixture builder's limit on a reference text.
const maxBuildableRefBytes = 256

// maxLiterals caps the distinct literals of one kind that become states.
const maxLiterals = 8

// cases builds the required sweep of an L1 trigger from its inputs: its
// variables, its resource, data, count and each references, and for a
// default or type change the variable itself. Every string, number and bool
// literal of either expression is an extra state of each input of a
// matching type. It returns no cases and a reason when an input has no
// states, as a local, module or self reference, or the sweep is over
// maxSweepCases.
func (c *classifier) cases(t Trigger, dir string, xs ...*exprInfo) ([]Case, string) {
	if why := computedConstant(xs...); why != "" {
		return []Case{}, why
	}
	lits, why := literals(t.Inlined, xs...)
	if why != "" {
		return []Case{}, why
	}
	// Keep a contextual refusal and its limit token even if a variable
	// type is unsupported too. In the sweep, variables still come first.
	var refs []caseInput
	seen := map[string]bool{}
	hasCount := slices.ContainsFunc(t.ContextualRefDetails, func(d RefDetail) bool { return d.Text == "count.index" })
	if hasCount && slices.ContainsFunc(t.ContextualRefDetails, func(d RefDetail) bool { return d.Text == "each.key" }) {
		// No block has both; the fixture builder refuses the pair.
		return []Case{}, "count.index and each.key in one expression"
	}
	for _, d := range t.ContextualRefDetails {
		if seen[d.Text] {
			continue
		}
		seen[d.Text] = true
		st, why := refStates(d, lits)
		if why != "" {
			return []Case{}, why
		}
		if st != nil {
			refs = append(refs, caseInput{name: d.Text, states: st, extra: refOrderStates(d)})
		}
	}
	var inputs []caseInput
	v := c.views[dir]
	addVar := func(in *Input, omittable bool) string {
		// A file outside the walk can declare the variable or override
		// its type, even when the file itself did not change.
		if v[0] == nil || v[1] == nil || v[0].unwalked || v[1].unwalked {
			return "the directory of var." + in.Name + " holds a file that is not read"
		}
		// A removed scalar still has its base type. Object samples
		// need the head declaration to recover the constraint.
		if v[1].vars[in.Name] == "" && strings.Contains(in.Type, "object") {
			return "var." + in.Name + " has no declaration at the head"
		}
		// The fixture receives the same constraint as the case generator,
		// even when a validation reads the variable already added below.
		if why := restoreObjectType(v[1], in); why != "" {
			return "the type of var." + in.Name + " " + why
		}
		if seen[in.Name] {
			return ""
		}
		seen[in.Name] = true
		ty := parseType(in.Type)
		if ty == cty.NilType {
			return "the type of var." + in.Name + " is outside the input sweep"
		}
		states := varStates(ty, omittable, lits)
		if holdsObject(ty) {
			if in.Declaration == nil || in.Declaration.Nullable == NullableOther {
				return "the nullability of var." + in.Name + " is unknown"
			}
			nullable := in.Declaration.Nullable != NullableFalse
			if def, ok := v[1].defaults[in.Name]; ok && (!def.Null || !nullable) {
				return "the default of var." + in.Name + " is outside its type"
			}
			if !nullable {
				states = slices.DeleteFunc(states, func(s caseState) bool { return s.in.Null })
			}
		}
		inputs = append(inputs, caseInput{name: in.Name, states: states, extra: orderStates(ty)})
		return ""
	}
	if t.Address != nil && (t.Category == CatDefault || t.Category == CatTypeValidation) {
		if name, ok := strings.CutPrefix(*t.Address, "var."); ok {
			in := c.inputs(v, []string{name})[0]
			if why := addVar(&in, t.Category == CatDefault); why != "" {
				return []Case{}, why
			}
		}
	}
	for i := range t.ReferencedInputs {
		in := &t.ReferencedInputs[i]
		if why := addVar(in, false); why != "" {
			return []Case{}, why
		}
		if v[0].vars[in.Name] == "" {
			if def, ok := v[1].defaults[in.Name]; ok {
				addDefault(inputs, in.Name, def)
			}
		}
	}
	inputs = append(inputs, refs...)
	// Instances and dynamic blocks follow the order and the duplicates of
	// a collection, so those triggers need the order states and the full
	// combination of the others.
	strict := slices.Contains(t.Levels, LevelL2) || t.Category == CatDynamic
	cases, why := sweepCases(inputs, strict)
	if why != "" {
		return cases, why
	}
	return boundedCases(cases)
}

// Keep room for the rest of the trigger and the fixture builder's copies
// of each input. Count the encoded values, including repeated inputs.
const maxCaseBytes = 64 << 10

func boundedCases(cases []Case) ([]Case, string) {
	size := 2 // brackets
	for i, c := range cases {
		b, err := json.Marshal(c)
		if err != nil {
			return nil, "an input case cannot be encoded"
		}
		if i > 0 {
			size++ // comma
		}
		size += len(b)
		if size > maxCaseBytes {
			return nil, fmt.Sprintf("the input cases exceed %d bytes", maxCaseBytes)
		}
	}
	return cases, ""
}

func holdsObject(ty cty.Type) bool {
	for ty.IsCollectionType() {
		ty = ty.ElementType()
	}
	return ty.IsObjectType() || ty.IsTupleType() && slices.ContainsFunc(ty.TupleElementTypes(), holdsObject)
}

// restoreObjectType recovers the newlines between attributes that the
// single-line variable summary lost. Drop comments, which the fixture
// grammar excludes, keeping the line breaks of line comments.
func restoreObjectType(side *view, in *Input) string {
	const unsupported = "is outside the fixture grammar"
	if !strings.Contains(in.Type, "object") {
		return ""
	}
	if side == nil {
		return unsupported
	}
	it := side.items["variable."+in.Name]
	if it == nil || it.block == nil {
		return unsupported
	}
	a := it.block.Body.Attributes["type"]
	if a == nil {
		return unsupported
	}
	src := a.Expr.Range().SliceBytes(it.src)
	if len(src) > maxExprBytes {
		return fmt.Sprintf("exceeds %d bytes", maxExprBytes)
	}
	tokens, diags := hclsyntax.LexExpression(src, "", hcl.InitialPos)
	if diags.HasErrors() {
		return unsupported
	}
	var b strings.Builder
	n, depth := 0, 0
	for _, tok := range tokens {
		switch tok.Type {
		case hclsyntax.TokenComment:
			if strings.HasSuffix(string(tok.Bytes), "\n") {
				b.WriteByte('\n')
			}
		case hclsyntax.TokenNewline, hclsyntax.TokenEOF:
			b.Write(tok.Bytes)
		default:
			// Stay within the fixture's token and nesting budgets, counting
			// optional wrappers too.
			n++
			switch tok.Type {
			case hclsyntax.TokenOParen:
				depth++
			case hclsyntax.TokenCParen:
				depth--
			}
			if n > 400 || depth > 20 || !fixtureTypeToken.Match(tok.Bytes) {
				return unsupported
			}
			b.Write(tok.Bytes)
		}
	}
	in.Type = b.String()
	return ""
}

// The fixture builder accepts only these tokens in a type constraint.
var fixtureTypeToken = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$|^[()\[\]{},=]$`)

// addDefault gives the input name, a variable the change adds, the state of
// its bare literal default, unless a state of the same value is there.
func addDefault(inputs []caseInput, name string, def CaseInput) {
	i := slices.IndexFunc(inputs, func(in caseInput) bool { return in.name == name })
	if i < 0 {
		return
	}
	same := func(st caseState) bool {
		return len(st.in.UnknownElements) == 0 && !st.in.Unknown && !st.in.Omitted &&
			(def.Null && st.in.Null || def.Value != nil && st.in.Value != nil && jsonEqual(def.Value, st.in.Value))
	}
	if !slices.ContainsFunc(inputs[i].states, same) {
		inputs[i].states = append(inputs[i].states, caseState{"default", def})
	}
}

// bareLiteral is the value of a bare literal: a quoted string with no
// interpolation or directive, true, false or null. Numbers, heredocs and
// anything else are not.
func bareLiteral(e hclsyntax.Expression, src []byte) (CaseInput, bool) {
	text := string(e.Range().SliceBytes(src))
	switch text {
	case "true", "false":
		return CaseInput{Value: raw(text == "true")}, true
	case "null":
		return CaseInput{Null: true}, true
	}
	t, ok := e.(*hclsyntax.TemplateExpr)
	if !ok || !strings.HasPrefix(text, `"`) || strings.Contains(text, "${") || strings.Contains(text, "%{") || len(t.Parts) > 1 {
		return CaseInput{}, false
	}
	if len(t.Parts) == 0 {
		return CaseInput{Value: raw("")}, true
	}
	lit, ok := t.Parts[0].(*hclsyntax.LiteralValueExpr)
	if !ok || !lit.Val.IsKnown() || lit.Val.IsNull() || lit.Val.Type() != cty.String {
		return CaseInput{}, false
	}
	return CaseInput{Value: raw(lit.Val.AsString())}, true
}

// orderStates are the order states of a list or set type: two distinct
// elements and a duplicate.
func orderStates(ty cty.Type) []caseState {
	if !ty.IsListType() && !ty.IsSetType() {
		return nil
	}
	el := ty.ElementType()
	a, b := sample(el), second(el)
	st := []caseState{{"duplicate", CaseInput{Value: raw([]any{a, a})}}}
	// A set needs one concrete element type. When any occurs inside
	// it, the two samples need not unify after Terraform conversion.
	if (!ty.IsSetType() || !el.HasDynamicTypes()) && !jsonEqual(raw(a), raw(b)) {
		st = append([]caseState{{"two", CaseInput{Value: raw([]any{a, b})}}}, st...)
	}
	return st
}

// refOrderStates are the order states of a splat reference: two instances
// with distinct values, and two with the same.
func refOrderStates(d RefDetail) []caseState {
	if !strings.Contains(d.Text, "[*]") || d.Kind != "resource" && d.Kind != "data" {
		return nil
	}
	el := cty.String
	if d.Type != nil {
		el = parseType(*d.Type)
	}
	return orderStates(cty.List(el))
}

// second is a known value of a type that differs from sample's where it
// can.
func second(ty cty.Type) any {
	switch ty {
	case cty.String, cty.DynamicPseudoType:
		return "b"
	case cty.Number:
		return 2
	case cty.Bool:
		return false
	}
	return zero(ty)
}

// comparisons are the operations that compare their operands.
var comparisons = []*hclsyntax.Operation{hclsyntax.OpEqual, hclsyntax.OpNotEqual, hclsyntax.OpLessThan,
	hclsyntax.OpLessThanOrEqual, hclsyntax.OpGreaterThan, hclsyntax.OpGreaterThanOrEqual}

// computedConstant returns why the sweep cannot cover an expression that
// compares an input with a value built from a constant call or template, such as
// var.cidr == lower("EVIL") or var.env == "${"app"}-prod": the value it
// singles out is computed, so no literal state reaches it.
func computedConstant(xs ...*exprInfo) string {
	why := ""
	for _, x := range xs {
		// One walk clears most texts, before the sides of each comparison.
		if x == nil || !holdsComputedConstant(x.expr) && !callsFunction(x.expr) {
			continue
		}
		_ = hclsyntax.VisitAll(x.expr, func(n hclsyntax.Node) hcl.Diagnostics {
			op, ok := n.(*hclsyntax.BinaryOpExpr)
			if !ok || why != "" || !slices.Contains(comparisons, op.Op) {
				return nil
			}
			for _, sides := range [][2]hclsyntax.Expression{{op.LHS, op.RHS}, {op.RHS, op.LHS}} {
				if len(sides[0].Variables()) > 0 && (holdsComputedConstant(sides[1]) || len(sides[1].Variables()) == 0 && callsFunction(sides[1])) {
					why = "an input is compared with a computed constant, which no case of the sweep reaches"
				}
			}
			return nil
		})
	}
	return why
}

func callsFunction(e hclsyntax.Expression) bool {
	found := false
	_ = hclsyntax.VisitAll(e, func(n hclsyntax.Node) hcl.Diagnostics {
		if _, ok := n.(*hclsyntax.FunctionCallExpr); ok {
			found = true
		}
		return nil
	})
	return found
}

// literalSet holds the distinct literals of the expressions, by kind.
type literalSet struct {
	strings []string
	numbers []string // as written, canonical JSON numbers
	bools   []bool
}

// literals collects the string, number and bool literals of expressions, and
// with keys the names of object keys, which a lookup singles out. Only a text
// with locals in place takes them: more states can push a sweep past its cap
// to fewer combinations, and such a text never verifies by a silent sweep.
func literals(keys bool, xs ...*exprInfo) (literalSet, string) {
	var ls literalSet
	strs, nums := map[string]bool{}, map[string]bool{}
	for _, x := range xs {
		if x == nil {
			continue
		}
		_ = hclsyntax.VisitAll(x.expr, func(n hclsyntax.Node) hcl.Diagnostics {
			if k, ok := n.(*hclsyntax.ObjectConsKeyExpr); ok && keys {
				if name, static := staticKey(k); static {
					strs[name] = true
				}
				return nil
			}
			lit, ok := n.(*hclsyntax.LiteralValueExpr)
			if !ok || lit.Val.IsNull() || !lit.Val.IsKnown() {
				return nil
			}
			switch lit.Val.Type() {
			case cty.String:
				strs[lit.Val.AsString()] = true
			case cty.Number:
				nums[lit.Val.AsBigFloat().Text('g', -1)] = true
			case cty.Bool:
				if b := lit.Val.True(); !slices.Contains(ls.bools, b) {
					ls.bools = append(ls.bools, b)
				}
			}
			return nil
		})
	}
	ls.strings, ls.numbers = slices.Sorted(maps.Keys(strs)), slices.Sorted(maps.Keys(nums))
	if len(ls.strings) > maxLiterals || len(ls.numbers) > maxLiterals {
		return ls, fmt.Sprintf("the expressions have more than %d string or number literals", maxLiterals)
	}
	return ls, ""
}

// literalStates are the extra states of a scalar of type ty: each literal
// of its kind that is not already a state, wrapped by wrap.
func literalStates(ty cty.Type, ls literalSet, have []caseState, wrap func(any) any) []caseState {
	type lit struct {
		label string
		v     any
	}
	var vals []lit
	switch ty {
	case cty.String:
		for i, s := range ls.strings {
			vals = append(vals, lit{fmt.Sprintf("str%d", i), s})
		}
	case cty.Number:
		for i, n := range ls.numbers {
			vals = append(vals, lit{fmt.Sprintf("num%d", i), json.Number(n)})
		}
	case cty.Bool:
		for i, b := range ls.bools {
			vals = append(vals, lit{fmt.Sprintf("bool%d", i), b})
		}
	case cty.DynamicPseudoType:
		return append(literalStates(cty.String, ls, have, wrap), literalStates(cty.Number, ls, have, wrap)...)
	}
	var out []caseState
	for _, l := range vals {
		in := CaseInput{Value: raw(wrap(l.v))}
		if slices.ContainsFunc(have, func(st caseState) bool { return st.in.Value != nil && jsonEqual(st.in.Value, in.Value) }) {
			continue
		}
		out = append(out, caseState{l.label, in})
	}
	return out
}

// sweepCases combines the input states, taking the first that fits the
// cap of maxSweepCases:
//  1. every combination of all states, order states included;
//  2. every combination of the other states, and one case per order state
//     with the rest typical;
//  3. for a strict trigger, nothing: no cases and a reason;
//  4. with no order states, every combination of the states;
//  5. every combination of the known states, and one case per other state of
//     each input, order states included, with the rest typical;
//  6. one typical case and one case per other state of each input, order
//     states included.
func sweepCases(inputs []caseInput, strict bool) ([]Case, string) {
	if len(inputs) == 0 {
		return []Case{{ID: "typical", Inputs: map[string]CaseInput{}}}, ""
	}
	full := make([]caseInput, len(inputs))
	extras := 0
	for i, in := range inputs {
		full[i] = caseInput{name: in.name, states: append(slices.Clone(in.states), in.extra...)}
		extras += len(in.extra)
	}
	if productSize(full) <= maxSweepCases {
		return productCases(full), ""
	}
	if n := productSize(inputs); n+extras <= maxSweepCases {
		return append(productCases(inputs), orderCases(inputs)...), ""
	}
	if strict {
		return []Case{}, fmt.Sprintf("the combined input sweep needs more than %d cases", maxSweepCases)
	}
	// Without order states the combination is enough; with them, a sweep
	// that drops them could not show a reorder or a dedupe.
	if extras == 0 && productSize(inputs) <= maxSweepCases {
		return productCases(inputs), ""
	}
	if cases := knownProduct(inputs, extras); cases != nil {
		return cases, ""
	}
	oneAtATime := 1
	for _, in := range full {
		oneAtATime += len(in.states) - 1
	}
	if oneAtATime > maxSweepCases {
		return []Case{}, fmt.Sprintf("the input sweep needs %d cases, over the cap of %d", oneAtATime, maxSweepCases)
	}
	typical := func() map[string]CaseInput {
		m := map[string]CaseInput{}
		for _, in := range full {
			m[in.name] = in.states[0].in
		}
		return m
	}
	out := []Case{{ID: "typical", Inputs: typical()}}
	used := map[string]bool{"typical": true}
	for _, in := range full {
		for _, st := range in.states[1:] {
			m := typical()
			m[in.name] = st.in
			id := caseID(in.name, st.label)
			for i := 2; used[id]; i++ {
				id = caseID(in.name, fmt.Sprintf("%s-%d", st.label, i))
			}
			used[id] = true
			out = append(out, Case{ID: id, Inputs: m})
		}
	}
	return out, ""
}

// knownProduct is every combination of the known states of the inputs, then
// one case per unknown, null and order state with the rest typical, or nil
// when that is over the cap or an input has no known state.
func knownProduct(inputs []caseInput, extras int) []Case {
	known := make([]caseInput, len(inputs))
	rest := make([]caseInput, len(inputs))
	n := extras
	for i, in := range inputs {
		known[i], rest[i] = caseInput{name: in.name}, caseInput{name: in.name, states: in.states[:1], extra: slices.Clone(in.extra)}
		for _, st := range in.states {
			if st.in.Value != nil && len(st.in.UnknownElements) == 0 {
				known[i].states = append(known[i].states, st)
			} else {
				rest[i].extra = append(rest[i].extra, st)
				n++
			}
		}
		if len(known[i].states) == 0 || known[i].states[0].label != in.states[0].label {
			return nil
		}
	}
	if productSize(known)+n > maxSweepCases {
		return nil
	}
	return append(productCases(known), orderCases(rest)...)
}

// productSize is the number of combinations, capped past maxSweepCases.
func productSize(inputs []caseInput) int {
	n := 1
	for _, in := range inputs {
		n *= len(in.states)
		if n > maxSweepCases {
			return maxSweepCases + 1
		}
	}
	return n
}

// orderCases are one case per order state of each input, every other
// input in its typical state, with ids in the product's label form.
func orderCases(inputs []caseInput) []Case {
	var out []Case
	for i, in := range inputs {
		for _, st := range in.extra {
			m := map[string]CaseInput{}
			labels := make([]string, len(inputs))
			for j, other := range inputs {
				m[other.name], labels[j] = other.states[0].in, other.states[0].label
			}
			m[in.name], labels[i] = st.in, st.label
			id := strings.Join(labels, ".")
			if len(id) > 64 {
				id = fmt.Sprintf("o-%02d", len(out)+1)
			}
			out = append(out, Case{ID: id, Inputs: m})
		}
	}
	return out
}

// productCases lists every combination of the input states, in input
// order. A case id joins the state labels with dots, or is c-NN when that
// is too long.
func productCases(inputs []caseInput) []Case {
	out := []Case{{Inputs: map[string]CaseInput{}}}
	labels := [][]string{nil}
	for _, in := range inputs {
		var next []Case
		var nextLabels [][]string
		for i, c := range out {
			for _, st := range in.states {
				m := maps.Clone(c.Inputs)
				m[in.name] = st.in
				next = append(next, Case{Inputs: m})
				nextLabels = append(nextLabels, append(slices.Clone(labels[i]), st.label))
			}
		}
		out, labels = next, nextLabels
	}
	for i := range out {
		out[i].ID = strings.Join(labels[i], ".")
		if len(out[i].ID) > 64 {
			out[i].ID = fmt.Sprintf("c-%02d", i+1)
		}
	}
	return out
}

// caseID is "<input>:<state>", with a splat's [*] dropped, other characters
// outside the id pattern replaced and the input cut so the id fits.
func caseID(name, label string) string {
	name = caseIDBad.ReplaceAllString(strings.ReplaceAll(name, "[*]", ""), "_")
	if limit := 64 - len(label) - 1; len(name) > limit {
		name = name[:limit]
	}
	return name + ":" + label
}

func raw(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// varStates are the states of a variable of type ty.
func varStates(ty cty.Type, omittable bool, lits literalSet) []caseState {
	st := append([]caseState{{"typical", CaseInput{Value: raw(sample(ty))}}}, shapeStates(ty, lits)...)
	if !ty.Equals(ty.WithoutOptionalAttributesDeep()) {
		st = slices.DeleteFunc(st, func(s caseState) bool { return s.label == "empty-element" })
		st = append(st, caseState{"required-only", CaseInput{Value: raw(sampleValue(ty, true))}})
	}
	st = append(st, caseState{"unknown", CaseInput{Unknown: true}}, caseState{"null", CaseInput{Null: true}})
	if omittable {
		st = append(st, caseState{"omitted", CaseInput{Omitted: true}})
	}
	return st
}

// shapeStates are the known states of a type beside its typical sample:
// for a collection none, an empty element, a null element, an unknown
// element and one element per literal; for a scalar zero and the literals.
func shapeStates(ty cty.Type, lits literalSet) []caseState {
	var st []caseState
	switch {
	case ty.IsListType() || ty.IsSetType():
		el := ty.ElementType()
		st = []caseState{
			{"empty", CaseInput{Value: raw([]any{})}},
			{"empty-element", CaseInput{Value: raw([]any{zero(el)})}},
			{"null-element", CaseInput{Value: raw([]any{nil})}},
			{"unknown-element", CaseInput{Value: raw([]any{nil}), UnknownElements: []json.RawMessage{raw(0)}}},
		}
		st = append(st, literalStates(el, lits, append(st, caseState{in: CaseInput{Value: raw([]any{sample(el)})}}), func(v any) any { return []any{v} })...)
	case ty.IsMapType():
		el := ty.ElementType()
		st = []caseState{
			{"empty", CaseInput{Value: raw(map[string]any{})}},
			{"empty-element", CaseInput{Value: raw(map[string]any{"k": zero(el)})}},
			{"null-element", CaseInput{Value: raw(map[string]any{"k": nil})}},
			{"unknown-element", CaseInput{Value: raw(map[string]any{"k": nil}), UnknownElements: []json.RawMessage{raw("k")}}},
		}
		st = append(st, literalStates(el, lits, append(st, caseState{in: CaseInput{Value: raw(map[string]any{"k": sample(el)})}}), func(v any) any { return map[string]any{"k": v} })...)
	case ty == cty.String || ty == cty.Number || ty == cty.Bool || ty == cty.DynamicPseudoType:
		st = []caseState{{"zero", CaseInput{Value: raw(zero(ty))}}}
		st = append(st, literalStates(ty, lits, append(st, caseState{in: CaseInput{Value: raw(sample(ty))}}), func(v any) any { return v })...)
	}
	return st
}

// noInputStates ends the reason of a reference the sweep has no states for.
const noInputStates = " has no input states, so the L1 sweep cannot stand in for it"

// refStates are the states of a contextual reference. A resource or data
// splat is a list of instances: one unknown instance first, then none, one
// with a null attribute and one known; a managed resource's id is never
// null, so its splat has no null instance. Any other resource or data
// reference is unknown first, then known, with the states of a collection of
// its type and the literals. count.index is 0 or 1 and each.key "a" or "".
// A path, terraform, local, module, self or each.value reference has no
// states, nor has a resource or data reference the fixture builder cannot
// stand in for (see buildableRef) or one with no attribute type that is no
// id: why says so.
func refStates(d RefDetail, lits literalSet) ([]caseState, string) {
	switch {
	case d.Kind == "path" || d.Kind == "terraform":
		// The fixture builder has no stand-in for them; cases it would
		// refuse would only fail the level.
		return nil, "a reference to " + d.Text + noInputStates
	case d.Text == "count.index":
		return []caseState{{"index0", CaseInput{Value: raw(0)}}, {"index1", CaseInput{Value: raw(1)}}}, ""
	case d.Text == "each.key":
		return []caseState{{"key", CaseInput{Value: raw("a")}}, {"empty-key", CaseInput{Value: raw("")}}}, ""
	case d.Kind != "resource" && d.Kind != "data":
		return nil, "a reference to " + d.Text + noInputStates
	}
	m := buildableRef.FindStringSubmatch(d.Text)
	// The builder stands in for an attribute with a type from the schema,
	// or for an id, which is a string; anything else it refuses.
	if m == nil || len(d.Text) > maxBuildableRefBytes || d.Type == nil && m[2] != "id" {
		return nil, "a reference to " + d.Text + noInputStates
	}
	el := cty.String
	if d.Type != nil {
		el = parseType(*d.Type)
		if el == cty.NilType {
			return nil, "the type of " + d.Text + " is outside the input sweep"
		}
	}
	if strings.Contains(d.Text, "[*]") {
		st := []caseState{
			{"unknown-element", CaseInput{Value: raw([]any{nil}), UnknownElements: []json.RawMessage{raw(0)}}},
			{"empty", CaseInput{Value: raw([]any{})}},
			{"null-element", CaseInput{Value: raw([]any{nil})}},
			{"known", CaseInput{Value: raw([]any{sample(el)})}},
		}
		// The id of a resource the module creates may be unknown, never
		// null; no caller can produce a null one.
		if _, attr, _ := strings.Cut(d.Text, "[*]."); d.Kind == "resource" && attr == "id" {
			st = slices.Delete(st, 2, 3)
		}
		return append(st, literalStates(el, lits, st, func(v any) any { return []any{v} })...), ""
	}
	st := []caseState{{"unknown", CaseInput{Unknown: true}}, {"known", CaseInput{Value: raw(sample(el))}}}
	return append(st, shapeStates(el, lits)...), ""
}

// parseType keeps explicit any distinct from an unsupported constraint.
// Like the fixture, TypeConstraint admits optional(T) but no default.
func parseType(s string) cty.Type {
	e, diags := hclsyntax.ParseExpression([]byte(s), "", hcl.InitialPos)
	if diags.HasErrors() {
		return cty.NilType
	}
	ty, diags := typeexpr.TypeConstraint(e)
	if diags.HasErrors() {
		return cty.NilType
	}
	return ty
}

// sample is a typical known value of a type.
func sample(ty cty.Type) any {
	return sampleValue(ty, false)
}

// sampleValue omits optional attributes at every depth when requiredOnly.
func sampleValue(ty cty.Type, requiredOnly bool) any {
	switch {
	case ty == cty.String, ty == cty.DynamicPseudoType:
		return "a"
	case ty == cty.Number:
		return 1
	case ty == cty.Bool:
		return true
	case ty.IsListType(), ty.IsSetType():
		return []any{sampleValue(ty.ElementType(), requiredOnly)}
	case ty.IsMapType():
		return map[string]any{"k": sampleValue(ty.ElementType(), requiredOnly)}
	case ty.IsObjectType():
		m := map[string]any{}
		for _, name := range slices.Sorted(maps.Keys(ty.AttributeTypes())) {
			if !requiredOnly || !ty.AttributeOptional(name) {
				m[name] = sampleValue(ty.AttributeType(name), requiredOnly)
			}
		}
		return m
	case ty.IsTupleType():
		out := []any{}
		for _, et := range ty.TupleElementTypes() {
			out = append(out, sampleValue(et, requiredOnly))
		}
		return out
	}
	return "a"
}

// zero is the empty value of a type: "", 0, false or an empty collection.
func zero(ty cty.Type) any {
	switch {
	case ty == cty.Number:
		return 0
	case ty == cty.Bool:
		return false
	case ty.IsObjectType(), ty.IsTupleType():
		return sampleValue(ty, true)
	case ty.IsListType(), ty.IsSetType():
		return []any{}
	case ty.IsMapType():
		return map[string]any{}
	}
	return ""
}
