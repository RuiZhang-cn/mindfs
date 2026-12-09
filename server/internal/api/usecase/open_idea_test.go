package usecase

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"mindfs/server/internal/fs"
)

func TestOpenInIDEAResolvesPathsAndLines(t *testing.T) {
	rootDir := t.TempDir()
	subDir := filepath.Join(rootDir, "src", "main")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	targetFile := filepath.Join(subDir, "LastPositionReader.java")
	if err := os.WriteFile(targetFile, []byte("class LastPositionReader {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	externalDir := t.TempDir()
	externalFile := filepath.Join(externalDir, "notes.txt")
	if err := os.WriteFile(externalFile, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	root := fs.NewRootInfo("boot", "boot", rootDir)
	service := Service{Registry: uploadTestRegistry{root: root}}

	origLookup := ideaBinaryLookup
	origStarter := ideaCommandStarter
	t.Cleanup(func() {
		ideaBinaryLookup = origLookup
		ideaCommandStarter = origStarter
	})

	var launchedBin string
	var launchedArgs []string
	ideaBinaryLookup = func() (string, error) { return `C:\IDEA\bin\idea64.exe`, nil }
	ideaCommandStarter = func(bin string, args []string) error {
		launchedBin = bin
		launchedArgs = append([]string(nil), args...)
		return nil
	}

	t.Run("relative path with explicit line and column", func(t *testing.T) {
		launchedBin = ""
		launchedArgs = nil
		out, err := service.OpenInIDEA(context.Background(), OpenInIDEAInput{
			RootID: root.ID,
			Path:   "src/main/LastPositionReader.java",
			Line:   62,
			Column: 8,
		})
		if err != nil {
			t.Fatalf("OpenInIDEA error: %v", err)
		}
		wantArgs := []string{"--line", "62", "--column", "8", targetFile}
		if launchedBin != `C:\IDEA\bin\idea64.exe` || !reflect.DeepEqual(launchedArgs, wantArgs) {
			t.Fatalf("launched (%q, %v), want (%q, %v)", launchedBin, launchedArgs, `C:\IDEA\bin\idea64.exe`, wantArgs)
		}
		if out.Path != filepath.ToSlash(targetFile) || out.Line != 62 || out.Column != 8 {
			t.Fatalf("unexpected output: %+v", out)
		}
	})

	t.Run("file URI with line range inside root", func(t *testing.T) {
		launchedArgs = nil
		slashFile := filepath.ToSlash(targetFile)
		uri := "file://" + slashFile
		if runtime.GOOS == "windows" {
			uri = "file:///" + slashFile
		}
		uri += "#L62-L192"
		out, err := service.OpenInIDEA(context.Background(), OpenInIDEAInput{
			RootID: root.ID,
			Path:   uri,
		})
		if err != nil {
			t.Fatalf("OpenInIDEA URI error: %v", err)
		}
		wantArgs := []string{"--line", "62", targetFile}
		if !reflect.DeepEqual(launchedArgs, wantArgs) {
			t.Fatalf("launched args = %v, want %v", launchedArgs, wantArgs)
		}
		if out.Line != 62 {
			t.Fatalf("out.Line = %d, want 62", out.Line)
		}
	})

	t.Run("external absolute path with colon line", func(t *testing.T) {
		launchedArgs = nil
		out, err := service.OpenInIDEA(context.Background(), OpenInIDEAInput{
			RootID: root.ID,
			Path:   filepath.ToSlash(externalFile) + ":15:4",
		})
		if err != nil {
			t.Fatalf("OpenInIDEA external error: %v", err)
		}
		wantArgs := []string{"--line", "15", "--column", "4", externalFile}
		if !reflect.DeepEqual(launchedArgs, wantArgs) {
			t.Fatalf("launched args = %v, want %v", launchedArgs, wantArgs)
		}
		if out.Path != filepath.ToSlash(externalFile) || out.Line != 15 || out.Column != 4 {
			t.Fatalf("unexpected output: %+v", out)
		}
	})

	t.Run("directory path omits --line", func(t *testing.T) {
		launchedArgs = nil
		out, err := service.OpenInIDEA(context.Background(), OpenInIDEAInput{
			RootID: root.ID,
			Path:   "src/main",
			Line:   25,
		})
		if err != nil {
			t.Fatalf("OpenInIDEA dir error: %v", err)
		}
		wantArgs := []string{subDir}
		if !reflect.DeepEqual(launchedArgs, wantArgs) {
			t.Fatalf("launched args = %v, want %v", launchedArgs, wantArgs)
		}
		if out.Line != 0 || out.Column != 0 {
			t.Fatalf("dir output should omit line/column: %+v", out)
		}
	})

	t.Run("missing file returns ErrNotExist", func(t *testing.T) {
		_, err := service.OpenInIDEA(context.Background(), OpenInIDEAInput{
			RootID: root.ID,
			Path:   "src/main/Missing.java",
		})
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected os.ErrNotExist, got %v", err)
		}
	})

	t.Run("missing IDEA binary returns ErrIDEANotFound", func(t *testing.T) {
		ideaBinaryLookup = func() (string, error) { return "", ErrIDEANotFound }
		_, err := service.OpenInIDEA(context.Background(), OpenInIDEAInput{
			RootID: root.ID,
			Path:   "src/main/LastPositionReader.java",
		})
		if !errors.Is(err, ErrIDEANotFound) {
			t.Fatalf("expected ErrIDEANotFound, got %v", err)
		}
	})
}
