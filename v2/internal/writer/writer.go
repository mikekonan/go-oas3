package writer

import (
	"bytes"
	"fmt"
	"os"
	"path"

	"github.com/dave/jennifer/jen"

	"github.com/mikekonan/go-oas3/v2/internal/configurator"
	"github.com/mikekonan/go-oas3/v2/internal/generator"
)

type Writer struct {
	config *configurator.Config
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

	files := []struct {
		into string
		code *jen.File
	}{
		{path.Join(writer.config.Path, "routes_gen.go"), result.RouterCode},
		{path.Join(writer.config.Path, "spec_gen.go"), result.SpecCode},
		{path.Join(writer.config.ComponentsPath, "components_gen.go"), result.ComponentsCode},
	}

	rendered := make([]bytes.Buffer, len(files))
	for i, f := range files {
		if err := f.code.Render(&rendered[i]); err != nil {
			return fmt.Errorf("render %s: %w", f.into, err)
		}
	}

	for i, f := range files {
		if err := os.WriteFile(f.into, rendered[i].Bytes(), 0o644); err != nil {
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
