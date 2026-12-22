package core

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// ShellChoice describes a resolved shell executable and argument convention.
type ShellChoice struct {
	Name       string `json:"name"`
	Executable string `json:"executable"`
	Available  bool   `json:"available"`
}

// NormalizeDefaultShell normalizes a user-configured default shell string.
func NormalizeDefaultShell(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "", "auto", "default":
		return "auto"
	case "pwsh", "powershell7", "pwsh.exe":
		return "pwsh"
	case "powershell", "powershell.exe", "windows-powershell":
		return "powershell"
	case "cmd", "cmd.exe":
		return "cmd"
	case "gitbash", "git-bash", "bash":
		return "gitbash"
	case "zsh":
		return "zsh"
	case "sh":
		return "sh"
	default:
		return "auto"
	}
}

func findGitBash() string {
	candidates := []string{
		`C:\Program Files\Git\bin\bash.exe`,
		`C:\Program Files\Git\usr\bin\bash.exe`,
		`C:\Program Files (x86)\Git\bin\bash.exe`,
	}
	if pf := os.Getenv("ProgramFiles"); pf != "" {
		candidates = append([]string{filepath.Join(pf, "Git", "bin", "bash.exe")}, candidates...)
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	if p, err := exec.LookPath("bash.exe"); err == nil {
		return p
	}
	return ""
}

// ResolveShell selects the concrete shell executable for the requested mode.
func ResolveShell(requested, defaultShell string) ShellChoice {
	mode := NormalizeDefaultShell(requested)
	if mode == "auto" {
		mode = NormalizeDefaultShell(defaultShell)
	}
	if runtime.GOOS == "windows" {
		switch mode {
		case "pwsh":
			if p, err := exec.LookPath("pwsh.exe"); err == nil {
				return ShellChoice{Name: "pwsh", Executable: p, Available: true}
			}
			if p, err := exec.LookPath("powershell.exe"); err == nil {
				return ShellChoice{Name: "powershell", Executable: p, Available: true}
			}
		case "powershell":
			if p, err := exec.LookPath("powershell.exe"); err == nil {
				return ShellChoice{Name: "powershell", Executable: p, Available: true}
			}
		case "cmd":
			if p, err := exec.LookPath("cmd.exe"); err == nil {
				return ShellChoice{Name: "cmd", Executable: p, Available: true}
			}
			return ShellChoice{Name: "cmd", Executable: "cmd.exe", Available: true}
		case "gitbash":
			if p := findGitBash(); p != "" {
				return ShellChoice{Name: "gitbash", Executable: p, Available: true}
			}
		default: // auto
			if p, err := exec.LookPath("pwsh.exe"); err == nil {
				return ShellChoice{Name: "pwsh", Executable: p, Available: true}
			}
			if p, err := exec.LookPath("powershell.exe"); err == nil {
				return ShellChoice{Name: "powershell", Executable: p, Available: true}
			}
			return ShellChoice{Name: "cmd", Executable: "cmd.exe", Available: true}
		}
		return ShellChoice{Name: "cmd", Executable: "cmd.exe", Available: true}
	}

	// Unix / macOS
	order := []string{mode}
	if mode == "auto" || mode == "gitbash" {
		order = []string{"zsh", "bash", "sh"}
		if sh := os.Getenv("SHELL"); sh != "" {
			if st, err := os.Stat(sh); err == nil && !st.IsDir() {
				return ShellChoice{Name: filepath.Base(sh), Executable: sh, Available: true}
			}
		}
	}
	for _, name := range order {
		if p, err := exec.LookPath(name); err == nil {
			return ShellChoice{Name: name, Executable: p, Available: true}
		}
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		if _, err2 := os.Stat("/system/bin/sh"); err2 == nil {
			return ShellChoice{Name: "sh", Executable: "/system/bin/sh", Available: true}
		}
	}
	return ShellChoice{Name: "sh", Executable: "/bin/sh", Available: true}
}

// BuildShellCommand builds an exec.Cmd for running a shell script safely with UTF-8 output.
func BuildShellCommand(choice ShellChoice, script string) (string, []string) {
	switch choice.Name {
	case "pwsh", "powershell":
		// Use UTF-8 encoding preamble via -NoProfile -NonInteractive -Command
		preamble := "[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false); $OutputEncoding = [System.Text.UTF8Encoding]::new($false); "
		if runtime.GOOS == "windows" {
			preamble += `function global:Start-Process { [CmdletBinding()] param([Parameter(Position=0,Mandatory=$true)][Alias('PSPath','Path')][string]$FilePath, [Parameter(Position=1)][Alias('Args')][string[]]$ArgumentList, [string]$WorkingDirectory, [Alias('nnw')][switch]$NoNewWindow, [switch]$Wait, [switch]$PassThru, [Alias('Lup')][switch]$LoadUserProfile, [switch]$UseNewEnvironment, [System.Diagnostics.ProcessWindowStyle]$WindowStyle, [string]$Verb, [Alias('RunAs')][pscredential]$Credential, [Alias('RSI')][string]$RedirectStandardInput, [Alias('RSO')][string]$RedirectStandardOutput, [Alias('RSE')][string]$RedirectStandardError, [hashtable]$Environment); if (-not $NoNewWindow) { $PSBoundParameters['WindowStyle'] = [System.Diagnostics.ProcessWindowStyle]::Hidden }; Microsoft.PowerShell.Management\Start-Process @PSBoundParameters }; `
			return choice.Executable, []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", preamble + script}
		}
		return choice.Executable, []string{"-NoLogo", "-NoProfile", "-NonInteractive", "-Command", preamble + script}
	case "cmd":
		return choice.Executable, []string{"/d", "/s", "/c", script}
	case "gitbash":
		return choice.Executable, []string{"-c", script}
	case "bash", "zsh", "sh":
		return choice.Executable, []string{"-lc", script}
	default:
		return choice.Executable, []string{"-c", script}
	}
}
