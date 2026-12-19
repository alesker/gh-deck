package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/template"
	"time"

	"go.yaml.in/yaml/v3"
)

type config struct {
	RefreshInterval time.Duration `yaml:"refreshInterval"`
	Keybindings     struct {
		PRs []shortcut `yaml:"prs"`
	} `yaml:"keybindings"`
}

func defaultConfig() config {
	return config{RefreshInterval: time.Minute}
}

type shortcut struct {
	Key     string `yaml:"key"`
	Name    string `yaml:"name"`
	Command string `yaml:"command"`
	script  *template.Template
}

func loadConfig(path string) (config, error) {
	f, err := os.Open(path)
	if err != nil {
		return config{}, err
	}
	defer f.Close()

	cfg := defaultConfig()
	if err := yaml.NewDecoder(f).Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return config{}, fmt.Errorf("%s: %w", path, err)
	}
	if cfg.RefreshInterval <= 0 {
		return config{}, fmt.Errorf("%s: refreshInterval must be positive (for example, 15s)", path)
	}

	seen := make(map[string]bool)
	for i := range cfg.Keybindings.PRs {
		binding := &cfg.Keybindings.PRs[i]
		if binding.Key == "" || strings.TrimSpace(binding.Command) == "" {
			return config{}, fmt.Errorf("%s: keybindings.prs entry %d needs a key and command", path, i+1)
		}
		switch binding.Key {
		case "a", "o", "r", "q", "enter", "up", "down", "left", "right", "j", "k", "pgup", "pgdown", "ctrl+c":
			return config{}, fmt.Errorf("%s: shortcut %q is reserved for a Deck action", path, binding.Key)
		}
		if seen[binding.Key] {
			return config{}, fmt.Errorf("%s: duplicate shortcut %q", path, binding.Key)
		}
		seen[binding.Key] = true
		if binding.Name == "" {
			binding.Name = binding.Key
		}
		binding.script, err = template.New(binding.Key).Parse(binding.Command)
		if err != nil {
			return config{}, fmt.Errorf("%s: shortcut %s: %w", path, binding.Key, err)
		}
	}
	return cfg, nil
}
