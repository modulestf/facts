// Package behaviour classifies a change to a Terraform module tree into
// triggers, one per AST-level change, and selects the verification levels
// each needs. It also validates the claims a reviewing model writes and
// evaluates them, with the triggers, against a ladder record. It reads files
// only and never runs Terraform.
package behaviour

// SchemaVersion is the schema_version of every document this package reads
// or writes.
const SchemaVersion = 1

// MaxTriggers caps the triggers of one report that select a level of the
// ladder, or no level for another reason; the rest are counted in
// Report.Capped and stay unverifiable.
const MaxTriggers = 40

// MaxOffLadderTriggers caps, apart from MaxTriggers, the triggers that no
// ladder level can verify: a version floor that selects compat alone, and
// a moved or renamed address, which selects no level. They stay
// unverifiable to claims-eval. Past it they are counted in Report.Capped
// too. A report lists at most MaxTriggers+MaxOffLadderTriggers.
const MaxOffLadderTriggers = 40

// Change kinds of an entry or a trigger.
const (
	KindAdded    = "added"
	KindRemoved  = "removed"
	KindModified = "modified"
	KindRenamed  = "renamed"
	KindMode     = "mode"
)

// Trigger categories, in the order of the design's list.
const (
	CatWrapper            = "wrapper-change"
	CatDefault            = "default-change"
	CatCountForEach       = "count-for_each-conditional-change"
	CatTypeValidation     = "type-validation-change"
	CatDynamic            = "dynamic-block-change"
	CatLocalsOutputs      = "locals-outputs-change"
	CatMoved              = "moved-or-renamed-address"
	CatVersionFloor       = "provider-version-floor-change"
	CatUnknownPropagation = "unknown-propagation-candidate"
	CatLiteral            = "literal-argument-change"
	CatResourceAddRemove  = "resource-added-or-removed"
	CatLifecycle          = "lifecycle-change"
	CatUnclassified       = "unclassified-change"
	CatNonHCL             = "non-hcl-dependency"
)

// Tokens of Trigger.Limit and TriggerState.Limit: a closed list, so a host
// can show the cause of an unverified trigger without free text.
const (
	LimitFileSize      = "file-size"
	LimitParser        = "parser-limit"
	LimitNoInputStates = "no-input-states"
	LimitModuleCallArg = "module-call-argument"
)

// Verification levels a trigger can select.
const (
	LevelL1     = "L1"
	LevelL2     = "L2" // terraform test with mock providers: computed values are known at plan
	LevelL3     = "L3"
	LevelL4     = "L4"
	LevelCompat = "compat"
)

// levelsOf is the selection of design D. A category with no level is
// unverifiable by design and its trigger carries a reason.
var levelsOf = map[string][]string{
	CatWrapper:            {LevelL1},
	CatDefault:            {LevelL1},
	CatCountForEach:       {LevelL1},
	CatTypeValidation:     {LevelL1},
	CatLocalsOutputs:      {LevelL1},
	CatUnknownPropagation: {LevelL1, LevelL3},
	CatDynamic:            {LevelL4},
	CatLiteral:            {LevelL4},
	CatResourceAddRemove:  {LevelL4},
	CatLifecycle:          {LevelL4},
	CatUnclassified:       {LevelL4},
	CatNonHCL:             {LevelL4},
	CatVersionFloor:       {LevelCompat},
	CatMoved:              {},
}

// catRank orders triggers at one location: the design's list order, with
// the unknown propagation candidate, which rides on another change, last.
var catRank = map[string]int{
	CatWrapper: 0, CatDefault: 1, CatCountForEach: 2, CatTypeValidation: 3, CatDynamic: 4,
	CatLocalsOutputs: 5, CatMoved: 6, CatVersionFloor: 7, CatLiteral: 8, CatResourceAddRemove: 9,
	CatLifecycle: 10, CatUnclassified: 11, CatNonHCL: 12, CatUnknownPropagation: 13,
}

// Report is the output of mtf-facts behaviour.
type Report struct {
	SchemaVersion int `json:"schema_version"`
	// Inert is set when every changed entry is inert.
	Inert    bool      `json:"inert"`
	Entries  []Entry   `json:"entries"`
	Triggers []Trigger `json:"triggers"`
	// Capped counts the triggers past MaxTriggers or MaxOffLadderTriggers,
	// left out of Triggers.
	Capped int `json:"capped"`
}

// Entry is one changed tree entry.
type Entry struct {
	Path string `json:"path"`
	// PreviousPath is the base path of a renamed entry.
	PreviousPath *string  `json:"previous_path,omitempty"`
	ChangeKind   string   `json:"change_kind"`
	Inert        bool     `json:"inert"`
	TriggerIDs   []string `json:"trigger_ids"`
}

// Trigger is one AST-level change with one category.
type Trigger struct {
	ID   string `json:"id"`
	File string `json:"file"`
	// Line is the head line, or the base line of something the change
	// removes; null for a change to a file as a whole.
	Line     *int   `json:"line"`
	Category string `json:"category"`
	// AlsoCategories are the categories of the triggers merged into this
	// one: same file, line, base and head expression. An optional field.
	AlsoCategories []string `json:"also_categories,omitempty"`
	// ExampleVersionFloor marks a Terraform core constraint at the head of
	// an example no configuration in either repository tree calls as a module.
	// The host still needs that example's successful head plan.
	ExampleVersionFloor bool    `json:"example_version_floor,omitempty"`
	ChangeKind          string  `json:"change_kind"`
	Address             *string `json:"address"`
	Attribute           *string `json:"attribute"`
	BaseExpr            *string `json:"base_expr"`
	HeadExpr            *string `json:"head_expr"`
	// ReferencedInputs are the variables the expressions read, with their
	// declared types.
	ReferencedInputs []Input `json:"referenced_inputs"`
	// ContextualRefs are the other references the expressions read, which
	// an evaluation must stand in for.
	ContextualRefs []string `json:"contextual_refs"`
	// ContextualRefDetails describe each contextual reference as written,
	// for the stand-ins of an L1 evaluation. An optional field.
	ContextualRefDetails []RefDetail `json:"contextual_ref_details"`
	// Pure is set when every function the expressions call is on the pure
	// function allowlist and neither reads self.
	Pure bool `json:"pure"`
	// Cases are the required cases of the L1 sweep, for a trigger that
	// selects L1. An optional field.
	Cases  []Case   `json:"cases,omitempty"`
	Levels []string `json:"levels"`
	Reason *string  `json:"reason"`
	// Limit is the Limit* token of a review tool limit that keeps the
	// classifier from reading the change: a file over the size limit or a
	// parser limit, or, for an L1 trigger, a reference with no input states.
	// An optional field.
	Limit string `json:"limit,omitempty"`
	// ForEachOnly marks a dynamic-block-change whose for_each alone changed,
	// routed to L1 on that for_each. An optional field.
	ForEachOnly bool `json:"for_each_only,omitempty"`
	// BaseAbsent marks a provider attribute the change adds: the base has
	// no such argument, and base_expr is the null Terraform reads in its
	// place. HeadAbsent is the same for an attribute the change removes.
	// Set only when the given schema, at each revision's provider source,
	// marks the name a plain attribute, the provider requirement is the same
	// at both revisions and neither writes the name as blocks; they never
	// change the category or the levels.
	// Optional fields.
	BaseAbsent bool `json:"base_absent,omitempty"`
	HeadAbsent bool `json:"head_absent,omitempty"`
	// Inlined marks a trigger whose expressions have locals put in place and
	// then differ. An optional field.
	Inlined bool `json:"inlined,omitempty"`
	// Follows marks a trigger whose state follows other triggers': an added
	// optional variable, which follows every trigger whose source range holds
	// a read of it, or a generated wrapper line passing one through, which
	// follows that variable's trigger. Such a trigger selects no level. An
	// empty list is a variable nothing reads. An optional field.
	Follows []string `json:"follows,omitzero"`
	// Declaration describes the variable block of a trigger at var.<name>,
	// at the head, in the trigger's module directory. An optional field.
	Declaration *Declaration `json:"declaration,omitempty"`
	// SchemaRequired says, for an argument or nested block of a resource or
	// data source, whether the schema given with --schema requires it at
	// that path: SchemaRequiredYes, SchemaRequiredNo or SchemaUnknown. Set
	// only with a schema. An optional field.
	SchemaRequired string `json:"schema_required,omitempty"`
	// Gate is the count or for_each of a managed resource the change adds,
	// at the head: whether an instance is made at all. Absent for any other
	// trigger, a resource with neither argument or both, or a trigger merged
	// with another. An optional field.
	Gate *Gate `json:"gate,omitempty"`

	// sids are the specs this trigger stands for, and followSIDs the specs
	// it follows, until the report numbers the triggers.
	sids, followSIDs []int
}

// Input is one variable a trigger reads.
type Input struct {
	Name string `json:"name"`
	Type string `json:"type"`
	// TypeChanged is set when both revisions declare the variable and with
	// different types: Type is then the head's alone. An optional field.
	TypeChanged bool `json:"type_changed,omitempty"`
	// Declaration describes the variable's block at the head in the
	// trigger's module directory, omitted when the directory does not
	// decompose or is not fully walked at either revision, or holds no such
	// variable at the head. An optional field.
	Declaration *Declaration `json:"declaration,omitempty"`
}

// Gate is the count or for_each argument of an added resource.
type Gate struct {
	// Attribute is "count" or "for_each".
	Attribute string `json:"attribute"`
	// Expr is the expression text, null when it is over the size limit.
	Expr *string `json:"expr"`
	// ReferencedInputs are the variables the expression reads, with their
	// declared types and declarations, as on a trigger.
	ReferencedInputs []Input `json:"referenced_inputs"`
	// ContextualRefs are the other references the expression reads.
	ContextualRefs []string `json:"contextual_refs"`
	// Pure is set when every function the expression calls is on the pure
	// function allowlist, it does not read self and every read of var names a
	// variable.
	Pure bool `json:"pure"`
}

// Declaration is what a variable block says, read with the HCL parser at
// the head.
type Declaration struct {
	// Added is set when the module directory has no variable of that name
	// at the base.
	Added bool `json:"added"`
	// Default is DefaultNull, DefaultLiteral, DefaultOther or DefaultNone.
	Default string `json:"default"`
	// Nullable is NullableUnset, NullableTrue, NullableFalse or
	// NullableOther.
	Nullable string `json:"nullable"`
}

// Values of Declaration.Default: a default that evaluates to null with no
// reference or function call; any other such constant; any other
// expression; no default argument.
const (
	DefaultNull    = "null"
	DefaultLiteral = "literal"
	DefaultOther   = "other"
	DefaultNone    = "none"
)

// Values of Declaration.Nullable: no nullable argument; the constant true
// or false; any other expression.
const (
	NullableUnset = "unset"
	NullableTrue  = "true"
	NullableFalse = "false"
	NullableOther = "other"
)

// Values of Trigger.SchemaRequired: a required attribute or a block type
// with min_items above 0; an attribute or block type that is neither; a
// provider, type or path the schema lacks.
const (
	SchemaRequiredYes = "required"
	SchemaRequiredNo  = "not_required"
	SchemaUnknown     = "unknown"
)
