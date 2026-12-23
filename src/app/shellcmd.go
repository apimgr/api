package app

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/apimgr/api/src/common/i18n"
	appmode "github.com/apimgr/api/src/mode"
)

// serverFlags lists every top-level flag this binary accepts, used as
// completion candidates for --shell completions/init.
var serverFlags = []string{
	"--help", "--version", "--status",
	"--mode", "--config", "--data", "--log", "--cache", "--backup", "--pid",
	"--address", "--port", "--baseurl", "--i2p", "--daemon", "--debug",
	"--color", "--lang", "--shell",
	"--service", "--maintenance", "--update",
}

// handleShellCommand implements `--shell completions|init|help [SHELL]`,
// per AI.md PART 8 shared flags.
func handleShellCommand(action, shell, binaryName string) {
	if code := handleShellCommandWithIO(action, shell, binaryName, os.Stdout, os.Stderr); code != 0 {
		os.Exit(code)
	}
}

func handleShellCommandWithIO(action, shell, binaryName string, stdout, stderr io.Writer) int {
	if shell == "" {
		shell = detectShell()
	}
	shell = normalizeShell(shell)

	switch action {
	case "help":
		return writeShellCommandOutput(stdout, stderr, shellHelpText(binaryName))
	case "completions":
		script, err := shellCompletionScript(binaryName, shell)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "❌", err)
			return 1
		}
		return writeShellCommandOutput(stdout, stderr, script)
	case "init":
		snippet, err := shellInitSnippet(binaryName, shell)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "❌", err)
			return 1
		}
		return writeShellCommandOutput(stdout, stderr, snippet)
	default:
		_, _ = fmt.Fprintf(stderr, "Unknown --shell action %q (expected completions, init, or help)\n", action)
		return 1
	}
}

func writeShellCommandOutput(stdout, stderr io.Writer, output string) int {
	n, err := io.WriteString(stdout, output)
	if err == nil && n != len(output) {
		err = io.ErrShortWrite
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, i18n.TranslateFormat(appmode.GetLang(), "cli.error_stdout_write", map[string]string{"reason": err.Error()}))
		return exIOErr
	}
	return 0
}

// detectShell infers the caller's shell from $SHELL when none is given
func detectShell() string {
	shellEnv := os.Getenv("SHELL")
	if shellEnv == "" {
		return "bash"
	}
	return filepath.Base(shellEnv)
}

func normalizeShell(shell string) string {
	switch shell {
	case "sh", "dash", "ksh":
		return "sh"
	case "pwsh", "powershell":
		return "powershell"
	default:
		return shell
	}
}

func printShellHelp(binaryName string) {
	if code := writeShellCommandOutput(os.Stdout, os.Stderr, shellHelpText(binaryName)); code != 0 {
		os.Exit(code)
	}
}

func shellHelpText(binaryName string) string {
	return i18n.TranslateFormat(appmode.GetLang(), "cli.shell_help", map[string]string{"binary_name": binaryName})
}

func shellInitSnippet(binaryName, shell string) (string, error) {
	switch shell {
	case "bash":
		return fmt.Sprintf("source <(%s --shell completions bash)\n", binaryName), nil
	case "zsh":
		return fmt.Sprintf("source <(%s --shell completions zsh)\n", binaryName), nil
	case "fish":
		return fmt.Sprintf("%s --shell completions fish | source\n", binaryName), nil
	case "sh":
		return fmt.Sprintf(". <(%s --shell completions sh)\n", binaryName), nil
	case "powershell":
		return fmt.Sprintf("%s --shell completions powershell | Out-String | Invoke-Expression\n", binaryName), nil
	default:
		return "", fmt.Errorf("unsupported shell %q", shell)
	}
}

func shellCompletionScript(binaryName, shell string) (string, error) {
	switch shell {
	case "bash":
		return bashServerCompletionScript(binaryName), nil
	case "zsh":
		return zshServerCompletionScript(binaryName), nil
	case "fish":
		return fishServerCompletionScript(binaryName), nil
	case "sh":
		return shServerCompletionScript(binaryName), nil
	case "powershell":
		return powershellServerCompletionScript(binaryName), nil
	default:
		return "", fmt.Errorf("unsupported shell %q (expected bash, zsh, fish, sh, dash, ksh, powershell, pwsh)", shell)
	}
}

func bashServerCompletionScript(binaryName string) string {
	fn := "_" + strings.ReplaceAll(binaryName, "-", "_") + "_completions"
	var b strings.Builder
	fmt.Fprintf(&b, "%s() {\n", fn)
	b.WriteString("  local cur\n")
	b.WriteString("  cur=\"${COMP_WORDS[COMP_CWORD]}\"\n")
	fmt.Fprintf(&b, "  COMPREPLY=($(compgen -W \"%s\" -- \"$cur\"))\n", strings.Join(serverFlags, " "))
	b.WriteString("}\n")
	fmt.Fprintf(&b, "complete -F %s %s\n", fn, binaryName)
	return b.String()
}

func zshServerCompletionScript(binaryName string) string {
	fn := "_" + strings.ReplaceAll(binaryName, "-", "_")
	var b strings.Builder
	fmt.Fprintf(&b, "#compdef %s\n\n", binaryName)
	fmt.Fprintf(&b, "%s() {\n", fn)
	b.WriteString("  local -a flags\n")
	b.WriteString("  flags=(\n")
	for _, f := range serverFlags {
		fmt.Fprintf(&b, "    %q\n", f)
	}
	b.WriteString("  )\n")
	b.WriteString("  _describe 'flag' flags\n")
	b.WriteString("}\n\n")
	fmt.Fprintf(&b, "compdef %s %s\n", fn, binaryName)
	return b.String()
}

func fishServerCompletionScript(binaryName string) string {
	var b strings.Builder
	for _, f := range serverFlags {
		name := strings.TrimPrefix(f, "--")
		fmt.Fprintf(&b, "complete -c %s -l %s\n", binaryName, name)
	}
	return b.String()
}

func shServerCompletionScript(binaryName string) string {
	var b strings.Builder
	b.WriteString("# POSIX sh has no native completion framework;\n")
	b.WriteString("# this script only lists valid flags.\n")
	fmt.Fprintf(&b, "# %s flags:\n", binaryName)
	for _, f := range serverFlags {
		fmt.Fprintf(&b, "#   %s\n", f)
	}
	return b.String()
}

func powershellServerCompletionScript(binaryName string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Register-ArgumentCompleter -Native -CommandName %s -ScriptBlock {\n", binaryName)
	b.WriteString("  param($wordToComplete, $commandAst, $cursorPosition)\n")
	b.WriteString("  $flags = @(\n")
	for _, f := range serverFlags {
		fmt.Fprintf(&b, "    %q\n", f)
	}
	b.WriteString("  )\n")
	b.WriteString("  $flags | Where-Object { $_ -like \"$wordToComplete*\" } | ForEach-Object {\n")
	b.WriteString("    [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_)\n")
	b.WriteString("  }\n")
	b.WriteString("}\n")
	return b.String()
}
