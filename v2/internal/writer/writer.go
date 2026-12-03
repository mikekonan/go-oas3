package writer

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"

	"github.com/dave/jennifer/jen"

	"github.com/mikekonan/go-oas3/v2/internal/configurator"
	"github.com/mikekonan/go-oas3/v2/internal/generator"
)

type Writer struct {
	config *configurator.Config
}

type renderedFile struct {
	into string
	code *jen.File
	text bytes.Buffer
}

func New(config *configurator.Config) *Writer {
	return &Writer{config: config}
}

// Write renders every file before it writes any: code that does not render
// leaves the previous output as it was, not empty or half new.
func (writer *Writer) Write(result *generator.Result) error {
	if err := writer.checkDirs(); err != nil {
		return err
	}

	files := []renderedFile{
		{into: path.Join(writer.config.Path, "routes_gen.go"), code: result.RouterCode},
		{into: path.Join(writer.config.Path, "spec_gen.go"), code: result.SpecCode},
		{into: path.Join(writer.config.ComponentsPath, "components_gen.go"), code: result.ComponentsCode},
	}

	for i := range files {
		if err := files[i].code.Render(&files[i].text); err != nil {
			return fmt.Errorf("render %s: %w", files[i].into, err)
		}
	}

	if err := sameNames(files); err != nil {
		return err
	}

	for _, f := range files {
		if err := os.WriteFile(f.into, f.text.Bytes(), 0o644); err != nil {
			return fmt.Errorf("write %s: %w", f.into, err)
		}
	}

	return nil
}

func (writer *Writer) checkDirs() error {
	isDir, err := writer.isDir(writer.config.Path)
	if err != nil {
		return fmt.Errorf("failed checking dir '%s': %v", writer.config.Path, err)
	}

	if !isDir {
		return fmt.Errorf("failed checking dir '%s': not directory", writer.config.Path)
	}

	isDir, err = writer.isDir(writer.config.ComponentsPath)
	if err != nil {
		return fmt.Errorf("failed checking dir '%s': %v", writer.config.ComponentsPath, err)
	}

	if !isDir {
		return fmt.Errorf("failed checking dir '%s': not directory", writer.config.ComponentsPath)
	}

	return nil
}

func (writer *Writer) isDir(path string) (bool, error) {
	file, err := os.Stat(path)
	if err != nil {
		return false, err
	}

	return file.IsDir(), nil

}

// sameNames: Go does not compile two declarations of one name in a
// package, or a field and a method of one type with one name. Schemas,
// enum values, parameters and operations all give names, and the name of
// one can be a name made from another, so the rendered code is checked,
// not each pair of sources. The files of one directory are one package.
func sameNames(files []renderedFile) error {
	var errs []error
	seen := map[string]bool{}
	add := func(f renderedFile, name string) {
		key := path.Dir(f.into) + " " + name
		if seen[key] {
			errs = append(errs, fmt.Errorf("%s: the spec gives the Go name %s to two things: rename one of them", path.Base(f.into), name))
		}

		seen[key] = true
	}

	for _, f := range files {
		file, err := parser.ParseFile(token.NewFileSet(), f.into, f.text.Bytes(), parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("parse %s: %w", f.into, err)
		}

		for _, decl := range file.Decls {
			for _, name := range declNames(decl) {
				add(f, name)
			}
		}
	}

	return errors.Join(errs...)
}

// declNames: the package-level names of decl, and each field or method as
// Type.Name, as fields and methods of one type share their names.
func declNames(decl ast.Decl) []string {
	var names []string
	switch d := decl.(type) {
	case *ast.FuncDecl:
		switch {
		case d.Recv != nil:
			names = append(names, typeName(d.Recv.List[0].Type)+"."+d.Name.Name)
		case d.Name.Name != "init":
			names = append(names, d.Name.Name)
		}
	case *ast.GenDecl:
		for _, spec := range d.Specs {
			switch s := spec.(type) {
			case *ast.TypeSpec:
				names = append(names, s.Name.Name)
				if st, ok := s.Type.(*ast.StructType); ok {
					for _, field := range st.Fields.List {
						for _, n := range fieldNames(field) {
							names = append(names, s.Name.Name+"."+n)
						}
					}
				}
			case *ast.ValueSpec:
				for _, n := range s.Names {
					if n.Name != "_" {
						names = append(names, n.Name)
					}
				}
			}
		}
	}

	return names
}

func fieldNames(field *ast.Field) []string {
	if len(field.Names) == 0 {
		return []string{typeName(field.Type)}
	}

	names := make([]string, 0, len(field.Names))
	for _, n := range field.Names {
		if n.Name != "_" {
			names = append(names, n.Name)
		}
	}

	return names
}

// typeName: T of T, *T, pkg.T, T[A] and T[A, B].
func typeName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.StarExpr:
		return typeName(e.X)
	case *ast.SelectorExpr:
		return e.Sel.Name
	case *ast.IndexExpr:
		return typeName(e.X)
	case *ast.IndexListExpr:
		return typeName(e.X)
	default:
		return ""
	}
}
