package usecase

import (
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"mindfs/server/internal/fs"
)

// ErrIDEANotFound indicates no IntelliJ IDEA launcher binary could be located.
var ErrIDEANotFound = errors.New("IntelliJ IDEA executable not found (install IDEA or set MINDFS_IDEA_BIN)")

type OpenInIDEAInput struct {
	RootID string
	Path   string
	Line   int
	Column int
}

type OpenInIDEAOutput struct {
	Path   string `json:"path"`
	Line   int    `json:"line,omitempty"`
	Column int    `json:"column,omitempty"`
}

var (
	ideaBinaryLookup   = findIDEABinary
	ideaCommandStarter = startIDEACommand

	fragmentLocationPattern = regexp.MustCompile(`(?i)^L(\d+)(?:C(\d+))?(?:-L?(\d+)(?:C(\d+))?)?$`)
	colonLocationPattern    = regexp.MustCompile(`^(.*?):(\d+)(?::(\d+)|-\d+)?$`)
)

func parseOpenFileLocation(raw string) (cleanPath string, line int, column int) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", 0, 0
	}
	isFileURI := len(trimmed) >= 7 && strings.EqualFold(trimmed[:7], "file://")
	base := trimmed
	if idx := strings.IndexByte(trimmed, '#'); idx >= 0 {
		frag := strings.TrimSpace(trimmed[idx+1:])
		if matches := fragmentLocationPattern.FindStringSubmatch(frag); len(matches) >= 2 {
			line, _ = strconv.Atoi(matches[1])
			if len(matches) >= 3 && matches[2] != "" {
				column, _ = strconv.Atoi(matches[2])
			}
			base = trimmed[:idx]
		} else {
			base = trimmed[:idx]
		}
	}
	if isFileURI {
		rest := base[7:]
		if len(rest) >= 10 && strings.EqualFold(rest[:10], "localhost/") {
			rest = rest[len("localhost"):]
		}
		if unescaped, err := url.PathUnescape(rest); err == nil {
			base = unescaped
		} else {
			base = rest
		}
	}
	base = strings.TrimSpace(base)
	if line <= 0 {
		if matches := colonLocationPattern.FindStringSubmatch(base); len(matches) >= 3 {
			prefix := matches[1]
			if !isSingleDrivePrefix(prefix) {
				if parsedLine, err := strconv.Atoi(matches[2]); err == nil && parsedLine > 0 {
					line = parsedLine
					base = prefix
					if len(matches) >= 4 && matches[3] != "" {
						if parsedCol, err := strconv.Atoi(matches[3]); err == nil && parsedCol > 0 {
							column = parsedCol
						}
					}
				}
			}
		}
	}
	base = fs.NormalizeWindowsLeadingSlash(strings.TrimSpace(base))
	return base, line, column
}

func isSingleDrivePrefix(value string) bool {
	if len(value) != 1 {
		return false
	}
	ch := value[0]
	return (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z')
}

func isUsableIDEABinary(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func firstMatchingGlobReverse(pattern string) string {
	if strings.TrimSpace(pattern) == "" {
		return ""
	}
	matches, err := filepath.Glob(pattern)
	if err != nil || len(matches) == 0 {
		return ""
	}
	sort.Sort(sort.Reverse(sort.StringSlice(matches)))
	for _, match := range matches {
		if isUsableIDEABinary(match) {
			return match
		}
	}
	return ""
}

func findIDEABinary() (string, error) {
	if configured := strings.TrimSpace(os.Getenv("MINDFS_IDEA_BIN")); configured != "" {
		if isUsableIDEABinary(configured) {
			return configured, nil
		}
	}
	switch runtime.GOOS {
	case "windows":
		for _, candidate := range []string{"idea64.exe", "idea.exe", "idea.cmd", "idea.bat"} {
			if found, err := exec.LookPath(candidate); err == nil && isUsableIDEABinary(found) {
				return found, nil
			}
		}
		programFiles := strings.TrimSpace(os.Getenv("ProgramFiles"))
		localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA"))
		patterns := []string{}
		if programFiles != "" {
			patterns = append(patterns,
				filepath.Join(programFiles, "JetBrains", "IntelliJ IDEA*", "bin", "idea64.exe"),
				filepath.Join(programFiles, "JetBrains", "IntelliJ IDEA*", "bin", "idea.exe"),
			)
		}
		if localAppData != "" {
			patterns = append(patterns,
				filepath.Join(localAppData, "Programs", "IntelliJ IDEA*", "bin", "idea64.exe"),
				filepath.Join(localAppData, "JetBrains", "Toolbox", "scripts", "idea.cmd"),
			)
		}
		for _, pattern := range patterns {
			if match := firstMatchingGlobReverse(pattern); match != "" {
				return match, nil
			}
		}
	case "darwin":
		if found, err := exec.LookPath("idea"); err == nil && isUsableIDEABinary(found) {
			return found, nil
		}
		candidates := []string{"/Applications/IntelliJ IDEA.app/Contents/MacOS/idea"}
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			candidates = append(candidates, filepath.Join(home, "Applications", "IntelliJ IDEA.app", "Contents", "MacOS", "idea"))
		}
		for _, candidate := range candidates {
			if isUsableIDEABinary(candidate) {
				return candidate, nil
			}
		}
	default:
		for _, candidate := range []string{"idea", "idea.sh"} {
			if found, err := exec.LookPath(candidate); err == nil && isUsableIDEABinary(found) {
				return found, nil
			}
		}
	}
	return "", ErrIDEANotFound
}

func startIDEACommand(bin string, args []string) error {
	cmd := exec.Command(bin, args...)
	configureIDEACommand(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}

// OpenInIDEA opens a project or external file/directory in local IntelliJ IDEA.
func (s *Service) OpenInIDEA(_ context.Context, in OpenInIDEAInput) (OpenInIDEAOutput, error) {
	if strings.TrimSpace(in.Path) == "" {
		return OpenInIDEAOutput{}, errors.New("path required")
	}
	cleanPath, parsedLine, parsedCol := parseOpenFileLocation(in.Path)
	if cleanPath == "" {
		return OpenInIDEAOutput{}, errors.New("path required")
	}
	line := in.Line
	if line <= 0 {
		line = parsedLine
	}
	column := in.Column
	if column <= 0 {
		column = parsedCol
	}

	var absPath string
	if strings.TrimSpace(in.RootID) != "" {
		if err := s.ensureRegistry(); err != nil {
			return OpenInIDEAOutput{}, err
		}
		root, err := s.Registry.GetRoot(in.RootID)
		if err != nil {
			return OpenInIDEAOutput{}, err
		}
		target, relPath, external, err := resolveFileReadTarget(root, cleanPath)
		if err != nil {
			return OpenInIDEAOutput{}, err
		}
		if external {
			absPath = filepath.Clean(cleanPath)
		} else {
			resolved, err := target.ResolvePath(relPath)
			if err != nil {
				return OpenInIDEAOutput{}, err
			}
			absPath = resolved
		}
	} else {
		if !filepath.IsAbs(cleanPath) {
			return OpenInIDEAOutput{}, errors.New("root required for relative path")
		}
		absPath = filepath.Clean(cleanPath)
	}

	info, err := os.Stat(absPath)
	if err != nil {
		return OpenInIDEAOutput{}, err
	}
	bin, err := ideaBinaryLookup()
	if err != nil {
		return OpenInIDEAOutput{}, err
	}

	args := make([]string, 0, 5)
	if !info.IsDir() && line > 0 {
		args = append(args, "--line", strconv.Itoa(line))
		if column > 0 {
			args = append(args, "--column", strconv.Itoa(column))
		}
	}
	args = append(args, absPath)

	if err := ideaCommandStarter(bin, args); err != nil {
		return OpenInIDEAOutput{}, err
	}
	outLine := 0
	outColumn := 0
	if !info.IsDir() && line > 0 {
		outLine = line
		if column > 0 {
			outColumn = column
		}
	}
	return OpenInIDEAOutput{
		Path:   filepath.ToSlash(absPath),
		Line:   outLine,
		Column: outColumn,
	}, nil
}
