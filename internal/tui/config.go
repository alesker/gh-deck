package tui

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"go.yaml.in/yaml/v3"
)

type Config struct {
	RefreshInterval time.Duration `yaml:"refreshInterval"`
	Keybindings     struct {
		PRs []shortcut `yaml:"prs"`
	} `yaml:"keybindings"`
}

func DefaultConfig() Config {
	return Config{RefreshInterval: time.Minute}
}

func LoadConfig(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()

	cfg := DefaultConfig()
	if err := yaml.NewDecoder(f).Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	if cfg.RefreshInterval <= 0 {
		return Config{}, fmt.Errorf("%s: refreshInterval must be positive (for example, 15s)", path)
	}

	if err := prepareShortcuts(cfg.Keybindings.PRs); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}
