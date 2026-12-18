package tui

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/list"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/apimgr/api/src/client/api"
	"github.com/apimgr/api/src/client/cmd"
	"github.com/apimgr/api/src/client/config"
	"github.com/apimgr/api/src/client/output"
	"github.com/apimgr/api/src/common/i18n"
	"github.com/apimgr/api/src/common/terminal"
)

// state is which screen of the TUI is active.
type state int

const (
	stateCategories state = iota
	stateCommands
	stateArgs
	stateOutput
	stateHelp
)

// categoryItem adapts a category name to list.Item.
type categoryItem struct {
	name string
	lang string
}

func (i categoryItem) Title() string { return i.name }
func (i categoryItem) Description() string {
	return i18n.TranslateFormat(i.lang, "cli.tui.commands_count", map[string]string{"count": fmt.Sprint(len(cmd.CategoryCommands(i.name)))})
}
func (i categoryItem) FilterValue() string { return i.name }

// commandItem adapts a cmd.Command to list.Item.
type commandItem struct {
	c    cmd.Command
	lang string
}

func (i commandItem) Title() string { return i.c.Name }
func (i commandItem) Description() string {
	key := "cli.commands." + i.c.Category + "." + i.c.Name + ".description"
	value := i18n.Translate(i.lang, key)
	if value == key {
		return i.c.Desc
	}
	return value
}
func (i commandItem) FilterValue() string { return i.c.Name + " " + i.Description() }

// Model is the bubbletea application model for api-cli's TUI.
type Model struct {
	state state
	theme TUITheme

	cfg    *config.CLIConfig
	client *api.Client
	build  cmd.BuildInfo
	lang   string

	categories list.Model
	commands   list.Model
	argsInput  textinput.Model
	outputView viewport.Model

	selectedCategory string
	selectedCommand  cmd.Command

	width, height int
	sizeMode      terminal.SizeMode
	layout        LayoutConfig
	err           error
	prevState     state
}

// Run launches the TUI and returns a process exit code, per PART 32
// error-handling conventions. It is wired to cmd.TUILauncher by main.go.
func Run(cfg *config.CLIConfig, client *api.Client, build cmd.BuildInfo) int {
	m := newModel(cfg, client, build)
	p := tea.NewProgram(m)
	finalModel, err := p.Run()
	if err != nil {
		fmt.Println(i18n.Translate(client.Lang, "cli.tui.launch_failed"))
		return cmd.ExitGeneral
	}
	if fm, ok := finalModel.(Model); ok && fm.err != nil {
		return cmd.ExitGeneral
	}
	return cmd.ExitSuccess
}

func newModel(cfg *config.CLIConfig, client *api.Client, build cmd.BuildInfo) Model {
	theme := themeByName(cfg.TUI.Theme)

	var catItems []list.Item
	for _, c := range cmd.Categories() {
		catItems = append(catItems, categoryItem{name: c, lang: client.Lang})
	}

	categories := list.New(catItems, list.NewDefaultDelegate(), 0, 0)
	categories.Title = "api-cli"
	categories.Styles.Title = lipgloss.NewStyle().
		Background(theme.Primary).
		Foreground(theme.Background).
		Padding(0, 1)

	commands := list.New(nil, list.NewDefaultDelegate(), 0, 0)

	ti := textinput.New()
	ti.Placeholder = i18n.Translate(client.Lang, "cli.tui.arguments_placeholder")
	ti.CharLimit = 512

	return Model{
		state:      stateCategories,
		theme:      theme,
		cfg:        cfg,
		client:     client,
		build:      build,
		lang:       client.Lang,
		categories: categories,
		commands:   commands,
		argsInput:  ti,
		outputView: viewport.New(),
		sizeMode:   terminal.SizeModeStandard,
		layout:     GetLayoutConfig(terminal.SizeModeStandard),
	}
}

// Init satisfies tea.Model.
func (m Model) Init() tea.Cmd {
	return nil
}

// Update satisfies tea.Model.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.sizeMode = terminal.SizeModeForDimensions(m.width, m.height)
		m.layout = GetLayoutConfig(m.sizeMode)
		m.applyLayout()
		return m, nil

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}

	var teaCmd tea.Cmd
	switch m.state {
	case stateCategories:
		m.categories, teaCmd = m.categories.Update(msg)
	case stateCommands:
		m.commands, teaCmd = m.commands.Update(msg)
	case stateArgs:
		m.argsInput, teaCmd = m.argsInput.Update(msg)
	case stateOutput:
		m.outputView, teaCmd = m.outputView.Update(msg)
	}
	return m, teaCmd
}

func (m *Model) applyLayout() {
	// Reserve one line each for header and footer chrome, but only when
	// the active SizeMode's LayoutConfig says to show them at all — Micro
	// terminals get a bare vertical stack with no chrome, per AI.md
	// PART 32's Screen Size Categories/GetLayoutConfig table.
	headerHeight := 0
	if m.layout.ShowHeader {
		headerHeight = 1
	}
	footerHeight := 0
	if m.layout.ShowFooter {
		footerHeight = 1
	}
	usableHeight := m.height - headerHeight - footerHeight
	if usableHeight < 3 {
		usableHeight = 3
	}
	usableWidth := m.width
	if usableWidth < 20 {
		usableWidth = 20
	}
	if m.layout.ShowSidebar && usableWidth > m.layout.SidebarWidth+20 {
		usableWidth -= m.layout.SidebarWidth
	}

	m.categories.SetSize(usableWidth, usableHeight)
	m.commands.SetSize(usableWidth, usableHeight)
	m.outputView.SetWidth(usableWidth)
	m.outputView.SetHeight(usableHeight)
	m.argsInput.SetWidth(usableWidth - 2)
}

func (m Model) handleKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	// Global keys that apply regardless of screen and regardless of
	// whether the active widget is in filter-editing mode.
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "q":
		if m.state == stateArgs {
			break
		}
		if m.categories.FilterState() == list.Filtering || m.commands.FilterState() == list.Filtering {
			break
		}
		return m, tea.Quit
	case "?":
		if m.state == stateArgs {
			break
		}
		if m.state == stateHelp {
			m.state = m.prevState
			return m, nil
		}
		m.prevState = m.state
		m.state = stateHelp
		return m, nil
	case "esc":
		switch m.state {
		case stateCommands:
			m.state = stateCategories
			return m, nil
		case stateArgs, stateOutput:
			m.state = stateCommands
			return m, nil
		case stateHelp:
			m.state = m.prevState
			return m, nil
		}
	}

	switch m.state {
	case stateCategories:
		if msg.String() == "enter" {
			if it, ok := m.categories.SelectedItem().(categoryItem); ok {
				m.selectedCategory = it.name
				var items []list.Item
				for _, c := range cmd.CategoryCommands(it.name) {
					items = append(items, commandItem{c: c, lang: m.lang})
				}
				m.commands.SetItems(items)
				m.commands.Title = it.name
				m.state = stateCommands
			}
			return m, nil
		}
		var teaCmd tea.Cmd
		m.categories, teaCmd = m.categories.Update(msg)
		return m, teaCmd

	case stateCommands:
		if msg.String() == "enter" {
			if it, ok := m.commands.SelectedItem().(commandItem); ok {
				m.selectedCommand = it.c
				m.argsInput.SetValue("")
				m.argsInput.Focus()
				m.state = stateArgs
				return m, textinput.Blink
			}
			return m, nil
		}
		var teaCmd tea.Cmd
		m.commands, teaCmd = m.commands.Update(msg)
		return m, teaCmd

	case stateArgs:
		if msg.String() == "enter" {
			args := strings.Fields(m.argsInput.Value())
			m.argsInput.Blur()
			result, err := m.runSelectedCommand(args)
			m.err = err
			m.outputView.SetContent(result)
			m.state = stateOutput
			return m, nil
		}
		var teaCmd tea.Cmd
		m.argsInput, teaCmd = m.argsInput.Update(msg)
		return m, teaCmd

	case stateOutput:
		var teaCmd tea.Cmd
		m.outputView, teaCmd = m.outputView.Update(msg)
		return m, teaCmd
	}

	return m, nil
}

// runSelectedCommand executes the selected command's Run function and
// captures its rendered output as a string for the viewport.
func (m Model) runSelectedCommand(args []string) (string, error) {
	c, ok := cmd.FindCommand(m.selectedCategory, m.selectedCommand.Name)
	if !ok {
		return "", fmt.Errorf("command no longer registered: %s %s", m.selectedCategory, m.selectedCommand.Name)
	}

	captured, err := output.Capture(func() error {
		return c.Run(m.client, &cmd.OutputOptions{Format: "table"}, args)
	})
	if err != nil {
		return i18n.Translate(m.lang, "cli.tui.command_failed"), err
	}
	return captured, nil
}

// View satisfies tea.Model.
func (m Model) View() tea.View {
	var body string
	switch m.state {
	case stateCategories:
		body = m.categories.View()
	case stateCommands:
		body = m.commands.View()
	case stateArgs:
		body = fmt.Sprintf(
			"%s %s\n\n%s\n%s",
			m.selectedCategory, m.selectedCommand.Name,
			m.selectedCommand.Usage,
			m.argsInput.View(),
		)
	case stateOutput:
		body = m.outputView.View()
	case stateHelp:
		body = helpText(m.lang)
	}

	if m.layout.ShowBorders {
		body = lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(m.theme.Muted).
			Render(body)
	}

	// Micro SizeMode is a bare vertical stack with no chrome, per AI.md
	// PART 32's Screen Size Categories table.
	if !m.layout.ShowHeader && !m.layout.ShowFooter {
		view := tea.NewView(body)
		view.AltScreen = true
		return view
	}

	parts := make([]string, 0, 3)
	if m.layout.ShowHeader {
		title := fmt.Sprintf("api-cli %s", m.build.Version)
		if m.layout.UseAbbrev {
			title = "api-cli"
		}
		parts = append(parts, lipgloss.NewStyle().
			Foreground(m.theme.Accent).
			Bold(true).
			Render(title))
	}
	parts = append(parts, body)
	if m.layout.ShowFooter {
		hint := i18n.Translate(m.lang, "cli.tui.footer_full")
		if m.layout.UseAbbrev {
			hint = i18n.Translate(m.lang, "cli.tui.footer_short")
		}
		parts = append(parts, lipgloss.NewStyle().
			Foreground(m.theme.Muted).
			Render(hint))
	}

	view := tea.NewView(lipgloss.JoinVertical(lipgloss.Left, parts...))
	view.AltScreen = true
	return view
}

func helpText(language ...string) string {
	lang := i18n.DefaultLanguage
	if len(language) > 0 && language[0] != "" {
		lang = language[0]
	}
	return strings.Join([]string{
		i18n.Translate(lang, "cli.tui.help_title"),
		"",
		"j/down, k/up      " + i18n.Translate(lang, "cli.tui.move_selection"),
		"/                 " + i18n.Translate(lang, "cli.tui.search_filter"),
		"enter             " + i18n.Translate(lang, "cli.tui.select_run"),
		"esc               " + i18n.Translate(lang, "cli.tui.go_back"),
		"?                 " + i18n.Translate(lang, "cli.tui.toggle_help"),
		"q, ctrl+c         " + i18n.Translate(lang, "cli.tui.quit"),
	}, "\n")
}
