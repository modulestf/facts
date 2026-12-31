package main

// Help text of behaviour and claims-eval.

const (
	jsonUsage    = "write the report as JSON, the only format"
	jsonRequired = "--json is required: JSON is the only output format"
)

const (
	behaviourShort = "Classify a change into triggers and the verification levels each needs"
	behaviourLong  = `Classify the change from a base tree to the module tree in <dir>. Give the
base tree with --base, or the change with --diff, a GitHub pull request files
list or a unified diff the base tree is rebuilt from; the report is the same
for every diff context size.

Every changed tree entry is listed. A documentation or metadata path is inert
when no read site in either revision's configuration can reach it, every
.tf file parsed and no .tf.json, .tofu or .tofu.json file is present. Read sites are as affected lists them, so any string that is
a path is one, except an IAM path that goes only to the path or path_prefix
of aws_iam_* blocks no expression reads by path or path_prefix, and a string a function only looks for or
removes, such as the "/" of replace(var.name, "/", "-"). A .tf file is inert
when its change is only comments, layout, blocks moved between files of one
directory, or a variable or output description that is a constant string at both;
one a file function, a path or a whole directory names also has a trigger for
its bytes. Every other change is
decomposed into triggers, one per AST-level change with one category, and
each trigger selects its levels: L1 offline expression evaluation, L3 curated
provider fixtures, L4 the example plans, or compat for a version floor. A
changed resource argument also yields an unknown-propagation-candidate
trigger when the provider schema given with --schema marks it Optional and
Computed, or when there is no schema, or it lacks the attribute. A changed
data source argument that is not a literal yields one at L1 only: L3 plans
no data source. An argument added to or removed from a resource or data
source reads as null at the other revision, marked base_absent or
head_absent, only when the given schema, at each revision's provider source,
marks it a plain attribute that is not write-only, the provider requirement
is the same at both revisions, and neither writes it as blocks. With
--schema, a resource or data source argument or block trigger also carries
schema_required: required, not_required or unknown at that path.

Each referenced input, and a trigger at var.<name>, carries the variable's
declaration at the head: added, default (null, literal, other or none) and
nullable (unset, true, false or other).

An added optional variable with a scope-invariant default, read only inside
the source of other triggers of its fully walked module directory, selects no
level and lists those triggers in follows; a generated wrapper line that
passes it through as try(each.value.N, var.defaults.N, <default>) follows it.

Triggers of one line with the same base and head expressions are merged
into one, the others' categories in also_categories, levels and cases the
union; a trigger with a null side is never merged. At most 40 triggers
that may need evidence are listed, and apart from them at most 40 that
no ladder level can verify: a version floor that selects compat alone and
a moved or renamed address. These stay unverifiable to claims-eval, as
before. capped counts the rest of both.

With --repository-root and --base, both trees must be full repository
snapshots. A host with a module root prefix must omit --repository-root.
example_version_floor marks a sole required_version floor trigger in a
.tf file directly in examples/<name>, with <name> in [A-Za-z0-9._-].
Its literal head floor must be newly declared or raise the readable base
floor with the same upper-bound clauses. The example must have no local
module caller at either revision. The host still needs that example's
own successful head plan.

The mark is absent across the run without --repository-root, with --diff,
or with an incomplete read-site scan, a gitlink, link, special or
unreadable entry, .gitmodules, a .terraform/ cache, or a filename
containing .tf, .tofu or .hcl, ignoring case. The allow list is
successfully parsed *.tf, *.tfvars, *.tfvars.<word> (including
*.tfvars.json), *.tfstate, *.tfstate.backup, *.tftpl, *.pkr.hcl,
.terraform.lock.hcl and .tflint.hcl. A <word> suffix uses only ASCII
letters, digits or underscores. All module sources must be plain
registry addresses or resolvable local paths within the repository.

It never runs Terraform. Exit 0 with the report, 2 on bad input, a limit or the timeout.`
	behaviourExample = `  mtf-facts behaviour ./head --diff files.json --json > behaviour.json
  mtf-facts behaviour ./head --base ./base --schema schema.json --json`
	behaviourBaseUsage           = "base `tree` the change started from"
	behaviourRepositoryRootUsage = "the head and --base are full repository trees, including all example callers"
	behaviourDiffUsage           = "change as a GitHub pull request files list or a unified diff `file`"
	behaviourSchemaUsage         = "terraform providers schema -json `file` that decides Optional and Computed, and a null side"
	behaviourChangeRequired      = "give the change with --base or --diff"
)

const (
	claimsEvalShort = "Validate review claims and evaluate them and the triggers against a ladder record"
	claimsEvalLong  = `Validate the claims file against the closed predicate schema, discarding each
invalid claim with a reason, map each claim to the trigger its params.node
names, and compute every claim's and trigger's state from the ladder record.

A claim is verified when its level's runs with a valid control have
observations about it and all agree, refuted when one contradicts it, and
unverifiable otherwise; an unknown, sensitive or redacted value leaves a value
claim unverifiable. A trigger is refuted when one of its claims is. A trigger
that selects L1 or L3 is decided by the tool's own base and head sweep from
runs with a valid control. The cases are samples, so it verifies only a change
whose two expressions are the same: any other is unverifiable, whatever the
sweep or the claims show. Each difference is listed in
its changes, and the ones no verified claim explains in outstanding, with complete and an evidence_digest bound to their
observations. A trigger that selects L4 is covered when its address
and changed attribute are in a planned example, no claim of it is
unverifiable, and every caller of the base gets the same change: each changed
part is a constant at both revisions, in no function or operator, or becomes
an added variable whose default keeps the value. A part that reads an
existing input is never covered, since an example can set it so that its plan
does not move. An added resource is covered whole. Covered does not say that
the change is safe. A merged trigger that selects both needs both. A trigger
with follows is verified or covered only when every trigger it follows is,
covered when one of them is; a dangling id or a cycle leaves it
unverifiable. An inert entry's triggers are inert; anything else is
unverifiable. Refuted outranks covered.

A record with runs needs --head-sha and --base-sha, and must name those
commits, so a record of another run cannot decide anything.

Exit 0 with the report, 2 on bad input, a record of other commits or the
timeout.`
	claimsEvalExample = `  mtf-facts claims-eval --behaviour behaviour.json --ladder ladder.json \
    --claims claims.json --json`
	claimsEvalBehaviourUsage = "behaviour --json report `file`"
	claimsEvalLadderUsage    = "ladder record `file`"
	claimsEvalClaimsUsage    = "claims `file` the reviewing model wrote"
	claimsEvalRequired       = "--behaviour and --ladder are required"
	claimsEvalHeadSHAUsage   = "head commit `sha` the ladder record must name; a record of another commit is refused"
	claimsEvalBaseSHAUsage   = "base commit `sha` the ladder record must name; a record of another commit is refused"
)
