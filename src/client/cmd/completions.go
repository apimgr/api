package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/apimgr/api/src/common/i18n"
)

// binName is the program name completions are generated for.
const binName = "api-cli"

// runCompletions implements `api-cli --shell completions [SHELL]` and
// `--shell init [SHELL]`, per AI.md PART 32 Shell Completions.
func runCompletions(action, shell string) error {
	return runCompletionsTo(action, shell, os.Stdout)
}

func runCompletionsTo(action, shell string, stdout io.Writer) error {
	if shell == "" {
		shell = detectShell()
	}
	shell = normalizeShell(shell)

	switch action {
	case "help":
		return writeShellOutput(stdout, i18n.TranslateFormat(outputLanguage, "cli.shell_help", map[string]string{"binary_name": binName}))
	case "completions":
		script, err := completionScript(shell)
		if err != nil {
			return err
		}
		return writeShellOutput(stdout, script)
	case "init":
		return printInitSnippetTo(stdout, shell)
	default:
		return fmt.Errorf("unknown --shell action %q (expected completions, init, or help)", action)
	}
}

// detectShell infers the caller's shell from $SHELL when none is given
// explicitly.
func detectShell() string {
	shellEnv := os.Getenv("SHELL")
	if shellEnv == "" {
		return "bash"
	}
	return filepath.Base(shellEnv)
}

func normalizeShell(shell string) string {
	switch shell {
	case "pwsh", "powershell":
		return "powershell"
	default:
		return shell
	}
}

func printInitSnippet(shell string) error {
	return printInitSnippetTo(os.Stdout, shell)
}

func printInitSnippetTo(stdout io.Writer, shell string) error {
	var output string
	switch shell {
	case "bash":
		output = fmt.Sprintf("source <(%s --shell completions bash)\n", binName)
	case "zsh":
		output = fmt.Sprintf("source <(%s --shell completions zsh)\n", binName)
	case "fish":
		output = fmt.Sprintf("%s --shell completions fish | source\n", binName)
	case "sh", "dash", "ksh":
		output = fmt.Sprintf("# %s: %s has no programmable completion, nothing to load\n", binName, shell)
	case "powershell":
		output = fmt.Sprintf("%s --shell completions powershell | Out-String | Invoke-Expression\n", binName)
	default:
		return fmt.Errorf("unsupported shell %q", shell)
	}
	return writeShellOutput(stdout, output)
}

type shellOutputWriteError struct {
	err error
}

func (e *shellOutputWriteError) Error() string {
	return fmt.Sprintf("cannot write to standard output: %v", e.err)
}

func (e *shellOutputWriteError) Unwrap() error {
	return e.err
}

func writeShellOutput(stdout io.Writer, output string) error {
	n, err := io.WriteString(stdout, output)
	if err == nil && n != len(output) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return &shellOutputWriteError{err: err}
	}
	return nil
}

func completionScript(shell string) (string, error) {
	shell = normalizeShell(shell)
	words := completionWords()

	switch shell {
	case "bash":
		return bashCompletionScript(words), nil
	case "zsh":
		return zshCompletionScript(words), nil
	case "fish":
		return fishCompletionScript(words), nil
	case "powershell":
		return powershellCompletionScript(words), nil
	default:
		if shell == "sh" || shell == "dash" || shell == "ksh" {
			return "", fmt.Errorf("%s", i18n.TranslateFormat(outputLanguage, "cli.error_no_completion_shell", map[string]string{"shell": shell}))
		}
		return "", fmt.Errorf("unsupported shell %q (completions are available for bash, zsh, fish, powershell, and pwsh)", shell)
	}
}

// completionWords returns every "category command" pair, plus bare
// categories, for use as completion candidates.
func completionWords() []string {
	var words []string
	for _, cat := range categories() {
		words = append(words, cat)
		for _, c := range categoryCommands(cat) {
			words = append(words, cat+" "+c.Name)
		}
	}
	return words
}

func bashCompletionScript(words []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "_%s_completions() {\n", strings.ReplaceAll(binName, "-", "_"))
	b.WriteString("  local cur words\n")
	b.WriteString("  cur=\"${COMP_WORDS[COMP_CWORD]}\"\n")
	b.WriteString("  words=\"")
	for _, w := range words {
		b.WriteString(strings.Fields(w)[0])
		b.WriteString(" ")
	}
	b.WriteString("\"\n")
	b.WriteString("  COMPREPLY=($(compgen -W \"$words\" -- \"$cur\"))\n")
	b.WriteString("}\n")
	fmt.Fprintf(&b, "complete -F _%s_completions %s\n", strings.ReplaceAll(binName, "-", "_"), binName)
	return b.String()
}

func zshCompletionScript(words []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#compdef %s\n\n", binName)
	fmt.Fprintf(&b, "_%s() {\n", strings.ReplaceAll(binName, "-", "_"))
	b.WriteString("  local -a subcommands\n")
	b.WriteString("  subcommands=(\n")
	seen := map[string]bool{}
	for _, w := range words {
		first := strings.Fields(w)[0]
		if seen[first] {
			continue
		}
		seen[first] = true
		fmt.Fprintf(&b, "    %q\n", first)
	}
	b.WriteString("  )\n")
	b.WriteString("  _describe 'command' subcommands\n")
	b.WriteString("}\n\n")
	fmt.Fprintf(&b, "compdef _%s %s\n", strings.ReplaceAll(binName, "-", "_"), binName)
	return b.String()
}

func fishCompletionScript(words []string) string {
	var b strings.Builder
	seen := map[string]bool{}
	for _, w := range words {
		first := strings.Fields(w)[0]
		if seen[first] {
			continue
		}
		seen[first] = true
		fmt.Fprintf(&b, "complete -c %s -n '__fish_use_subcommand' -a '%s'\n", binName, first)
	}
	return b.String()
}

func powershellCompletionScript(words []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Register-ArgumentCompleter -Native -CommandName %s -ScriptBlock {\n", binName)
	b.WriteString("  param($wordToComplete, $commandAst, $cursorPosition)\n")
	b.WriteString("  $commands = @(\n")
	seen := map[string]bool{}
	for _, w := range words {
		first := strings.Fields(w)[0]
		if seen[first] {
			continue
		}
		seen[first] = true
		fmt.Fprintf(&b, "    %q\n", first)
	}
	b.WriteString("  )\n")
	b.WriteString("  $commands | Where-Object { $_ -like \"$wordToComplete*\" } | ForEach-Object {\n")
	b.WriteString("    [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_)\n")
	b.WriteString("  }\n")
	b.WriteString("}\n")
	return b.String()
}
