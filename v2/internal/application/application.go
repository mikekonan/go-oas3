package application

import (
	"github.com/mikekonan/go-oas3/v2/internal/generator"
	"github.com/mikekonan/go-oas3/v2/internal/loader"
	"github.com/mikekonan/go-oas3/v2/internal/writer"
)

type Application struct {
	loader    *loader.Loader
	generator *generator.Generator
	writer    *writer.Writer
}

func New(l *loader.Loader, g *generator.Generator, w *writer.Writer) *Application {
	return &Application{loader: l, generator: g, writer: w}
}

func (app *Application) Run() error {
	swagger, err := app.loader.Load()

	if err != nil {
		return err
	}

	if err := app.generator.Check(swagger); err != nil {
		return err
	}

	result, err := app.generator.Generate(swagger)
	if err != nil {
		return err
	}

	return app.writer.Write(result)
}
