package configurator

import (
	"context"
	"fmt"
	"go/token"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/heetch/confita"
	"github.com/heetch/confita/backend/flags"
)

type Config struct {
	SwaggerAddr string `config:"swagger-addr,required"`
	Package     string `config:"package,required"`
	Path        string `config:"path,required"`

	ComponentsPackage string `config:"componentsPackage"`
	ComponentsPath    string `config:"componentsPath"`

	Authorization string `config:"authorization,short=a,description=a list of comma-separated key:value pairs to be sent as headers alongside each http request"`

	// PassRawRequest is kept so v1 build scripts still run. The raw request
	// and body are always there now.
	PassRawRequest    bool `config:"pass-raw-request,description=kept for v1; does nothing, the raw request is always passed"`
	PrioritizeXGoType bool `config:"prioritize-x-go-type,description=prioritize x-go-type declaration over schema type, if both are provided"`
	DefaultGenerics   bool `config:"default-generics,description=emit generic response builder per operation by default (can be overridden per-operation with x-go-generics)"`
	// Compat keeps the v1.0.81 behaviour on the wire.
	Compat bool `config:"compat,description=behave on the wire as v1.0.81"`
}

func (config *Config) Defaults() *Config {
	config.SwaggerAddr = "swagger.yaml"

	return config
}

func (config *Config) Headers() (http.Header, error) {
	headers := strings.Split(config.Authorization, ",")
	out := make(http.Header)

	for _, header := range headers {
		keyValue := strings.Split(header, ":")
		if len(keyValue) != 2 {
			return nil, fmt.Errorf("invalid header format: %q", header)
		}

		out[keyValue[0]] = []string{keyValue[1]}
	}

	return out, nil
}

type Configurator struct {
	config *Config
}

func New(config *Config) *Configurator {
	return &Configurator{config: config}
}

func (configurator *Configurator) concatPaths(filePath string) (string, error) {
	if filePath == "" {
		return "", nil
	}
	if filePath[0] == '.' {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}

		return path.Join(wd, filePath), nil
	}

	return filePath, nil
}

func (configurator *Configurator) LoadFlags() (err error) {
	if err := confita.NewLoader(flags.NewBackend()).Load(context.Background(), configurator.config); err != nil {
		return err
	}

	if configurator.config.Path, err = configurator.concatPaths(configurator.config.Path); err != nil {
		return err
	}

	if configurator.config.ComponentsPackage == "" {
		configurator.config.ComponentsPackage = configurator.config.Package
	}

	// ComponentsPath must go through the same cwd-prepending as Path:
	// errVarsPackagesShared compares the two as strings, so a mismatch like
	// "./out" vs "/cwd/out" splits the err-var declarations into both files
	// and breaks compilation.
	if configurator.config.ComponentsPath == "" {
		configurator.config.ComponentsPath = configurator.config.Path
	} else if configurator.config.ComponentsPath, err = configurator.concatPaths(configurator.config.ComponentsPath); err != nil {
		return err
	}

	// The package is named after its directory, so the name of the
	// directory must be a Go name: my-pkg made files that do not parse.
	for _, dir := range []string{configurator.config.Path, configurator.config.ComponentsPath} {
		if name := filepath.Base(dir); !token.IsIdentifier(name) {
			return fmt.Errorf("%s: the package is named after the directory, and %q is not a Go name", dir, name)
		}
	}

	return nil
}
