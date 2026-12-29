package facts

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

const hclPath = "github.com/hashicorp/hcl/v2"

// listedPackage is what the guard reads of go list's output.
type listedPackage struct {
	ImportPath, Dir, Export string
	GoFiles                 []string
	Module                  *struct{ Main bool }
}

// evaluations returns the places where files use a function that evaluates an
// expression: one that takes an *hcl.EvalContext, however it is named or
// called, or the reader of type constraints that evaluates defaults.
func evaluations(set *token.FileSet, path string, files []*ast.File, imp types.Importer) ([]token.Position, error) {
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}}
	if _, err := (&types.Config{Importer: imp}).Check(path, set, files, info); err != nil {
		return nil, err
	}
	var out []token.Position
	for id, obj := range info.Uses {
		f, ok := obj.(*types.Func)
		if !ok {
			continue
		}
		found := f.FullName() == hclPath+"/ext/typeexpr.TypeConstraintWithDefaults"
		for p := range f.Signature().Params().Variables() {
			found = found || types.TypeString(p.Type(), nil) == "*"+hclPath+".EvalContext"
		}
		if found {
			out = append(out, set.Position(id.Pos()))
		}
	}
	return out, nil
}

// TestEvaluationGuarded holds every evaluation of an expression in the
// repository to this package's constant.go.
func TestEvaluationGuarded(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Dir,Export,GoFiles,Module",
		"./...", hclPath+"/gohcl", hclPath+"/hcldec")
	cmd.Dir, cmd.Stderr = filepath.Join("..", ".."), os.Stderr
	text, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	exports := map[string]string{}
	var own []listedPackage
	for dec := json.NewDecoder(bytes.NewReader(text)); ; {
		var p listedPackage
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		exports[p.ImportPath] = p.Export
		if p.Module != nil && p.Module.Main {
			own = append(own, p)
		}
	}
	set := token.NewFileSet()
	imp := importer.ForCompiler(set, "gc", func(path string) (io.ReadCloser, error) { return os.Open(exports[path]) })

	guarded := 0
	for _, p := range own {
		var files []*ast.File
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(set, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, f)
		}
		at, err := evaluations(set, p.ImportPath, files, imp)
		if err != nil {
			t.Fatal(err)
		}
		for _, pos := range at {
			if filepath.Base(p.Dir) == "facts" && filepath.Base(pos.Filename) == "constant.go" {
				guarded++
				continue
			}
			t.Errorf("%s: an expression is evaluated outside constant.go", pos)
		}
	}
	if guarded != 2 {
		t.Errorf("%d evaluations in constant.go, want 2", guarded)
	}

	// Each form of an evaluation is found, and a field or method of the same
	// name is not.
	const src = `package p

import (
	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/ext/typeexpr"
	"github.com/hashicorp/hcl/v2/gohcl"
	"github.com/hashicorp/hcl/v2/hcldec"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

type own struct{ Value func(int) int }

func f(e hclsyntax.Expression, b hcl.Body, s hcldec.Spec, o own) {
	e.Value(nil)
	g := e.Value
	hclsyntax.Expression.Value(e, nil)
	gohcl.DecodeExpression(e, nil, g)
	hcldec.Decode(b, s, nil)
	typeexpr.TypeConstraintWithDefaults(e)
	typeexpr.TypeConstraint(e)
	o.Value(1)
}
`
	f, err := parser.ParseFile(set, "forms.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	at, err := evaluations(set, "p", []*ast.File{f}, imp)
	if err != nil {
		t.Fatal(err)
	}
	var lines []int
	for _, pos := range at {
		lines = append(lines, pos.Line)
	}
	slices.Sort(lines)
	if want := []int{14, 15, 16, 17, 18, 19}; !slices.Equal(lines, want) {
		t.Errorf("evaluations found at lines %v, want %v", lines, want)
	}
}
