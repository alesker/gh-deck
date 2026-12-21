package tui

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"text/template"

	"gh-deck/internal/pullrequest"

	tea "charm.land/bubbletea/v2"
	"github.com/alesker/pearls/tiles"
	"github.com/charmbracelet/x/ansi"
)

const (
	addKey     = "a"
	openKey    = "o"
	refreshKey = "r"
	quitKey    = "q"
)

type shortcut struct {
	Key     string `yaml:"key"`
	Name    string `yaml:"name"`
	Command string `yaml:"command"`
	script  *template.Template
}

func configureGridKeys(keys *tiles.KeyMap) {
	keys.Activate.SetKeys(openKey)
	keys.Activate.SetHelp(openKey, "open")
	keys.Next.Unbind()
	keys.Previous.Unbind()
	keys.First.Unbind()
	keys.Last.Unbind()
}

func prepareShortcuts(shortcuts []shortcut) error {
	seen := make(map[string]bool)
	for i := range shortcuts {
		binding := &shortcuts[i]
		if binding.Key == "" || strings.TrimSpace(binding.Command) == "" {
			return fmt.Errorf("keybindings.prs entry %d needs a key and command", i+1)
		}
		switch binding.Key {
		case addKey, openKey, refreshKey, quitKey, "enter", "up", "down", "left", "right", "j", "k", "pgup", "pgdown", "ctrl+c":
			return fmt.Errorf("shortcut %q is reserved for a Deck action", binding.Key)
		}
		if seen[binding.Key] {
			return fmt.Errorf("duplicate shortcut %q", binding.Key)
		}
		seen[binding.Key] = true
		if binding.Name == "" {
			binding.Name = binding.Key
		}
		script, err := template.New(binding.Key).Parse(binding.Command)
		if err != nil {
			return fmt.Errorf("shortcut %s: %w", binding.Key, err)
		}
		binding.script = script
	}
	return nil
}

func (m *deck) controls() string {
	controls := " " + addKey + " Add PR  ·  " + openKey + " Open  ·  " + refreshKey + " Refresh  ·  " + quitKey + " Quit"
	if len(m.views) > 1 {
		controls = " Tab Views  · " + controls
	}
	return controls
}

func (m *deck) handleKey(msg tea.KeyPressMsg) tea.Cmd {
	v := m.active
	key := msg.String()
	if key == "ctrl+c" || (key == quitKey && !m.input.Focused()) {
		return tea.Quit
	}
	if key == "esc" && m.input.Focused() {
		m.cancelAddPR()
		return nil
	}
	if !m.fits() {
		return nil
	}
	if m.input.Focused() {
		if key == "enter" {
			return m.submitURL()
		}
		return m.updateInput(msg)
	}

	// Configured shortcuts take precedence over unreserved navigation keys.
	for _, binding := range m.shortcuts {
		if key != binding.Key {
			continue
		}
		if pr, selected := v.selected(); selected {
			return m.runShortcut(binding, pr.Ref)
		}
		return nil
	}
	switch key {
	case "tab", "shift+tab":
		step := 1
		if key == "shift+tab" {
			step = -1
		}
		next := (slices.Index(m.views, v) + step + len(m.views)) % len(m.views)
		return m.switchView(m.views[next])
	case refreshKey:
		if v.operation == idle {
			v.notice, v.err = "", nil
			return m.load()
		}
	case addKey:
		if v.operation == idle {
			return m.beginAddPR()
		}
	default:
		return m.updateGrid(msg)
	}
	return nil
}

type commandFinished struct {
	view *prView
	name string
	err  error
}

func (m *deck) openPR(msg prActivated) tea.Cmd {
	for _, pr := range msg.view.PRs {
		if pr.ID == msg.id {
			return m.runCommand(msg.view, pr.Host, "Open on GitHub", "gh", "pr", "view", "--web", "--", pr.URL)
		}
	}
	return nil
}

func (m *deck) runShortcut(binding shortcut, ref pullrequest.Ref) tea.Cmd {
	var command strings.Builder
	if err := binding.script.Execute(&command, ref); err != nil {
		m.active.err = fmt.Errorf("%s: %w", binding.Name, err)
		return nil
	}
	return m.runCommand(m.active, ref.Host, binding.Name, "sh", "-c", command.String())
}

func (m *deck) runCommand(v *prView, host, name, program string, args ...string) tea.Cmd {
	v.err = nil
	cmd := exec.CommandContext(m.ctx, program, args...)
	cmd.Env = append(os.Environ(), "GH_HOST="+host)
	run := tea.ExecProcess(cmd, func(err error) tea.Msg { return commandFinished{view: v, name: name, err: err} })
	if m.reportAppearance {
		// Stop appearance reports before handing the terminal to the child.
		return tea.Sequence(tea.Raw(ansi.ResetModeLightDark), run)
	}
	return run
}

func (m *deck) finishCommand(msg commandFinished) tea.Cmd {
	if msg.err != nil {
		msg.view.err = fmt.Errorf("%s: %w", msg.name, msg.err)
	}
	if m.reportAppearance {
		// The palette may have changed while the child owned the terminal.
		return tea.Sequence(tea.Raw(ansi.SetModeLightDark), m.refreshTerminalColors())
	}
	return nil
}
