package plumber

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestNewAnalysisVersion(t *testing.T) {
	d := t.TempDir()
	analysis := NewAnalysis().WithWorkdir(d)
	if analysis.Version != AnalysisFileVersion {
		t.Errorf("expected version %d, got %d", AnalysisFileVersion, analysis.Version)
	}
	t.Logf("%+v", analysis)
	if err := analysis.Write(); err != nil {
		t.Fatal(err)
	}

	diskAnalysis, err := analysis.Read()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", diskAnalysis)
	if diskAnalysis.Version != AnalysisFileVersion {
		t.Errorf("expected version %d, got %d", AnalysisFileVersion, diskAnalysis.Version)
	}
}

func TestMissingAnalysisVersion(t *testing.T) {
	contents := map[string]any{}
	b, err := json.Marshal(contents)
	if err != nil {
		t.Fatal(err)
	}
	d := t.TempDir()
	f, err := os.Create(filepath.Join(d, AnalysisFile))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = f.Close()
	}()
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
	analysis, err := NewAnalysis().WithWorkdir(d).Read()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", analysis)
	if analysis.Version != 1 {
		t.Errorf("expected version %d, got %d", 1, analysis.Version)
	}
	if err := analysis.Write(); err != nil {
		t.Fatal(err)
	}
	diskAnalysis, err := analysis.Read()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", diskAnalysis)
	if diskAnalysis.Version != 1 {
		t.Errorf("expected version %d, got %d", 1, diskAnalysis.Version)
	}
}

func TestEmptyWorkdir(t *testing.T) {
	contents := map[string]any{}
	b, err := json.Marshal(contents)
	if err != nil {
		t.Fatal(err)
	}
	d := t.TempDir()
	f, err := os.Create(filepath.Join(d, AnalysisFile))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = f.Close()
	}()
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
	analysis, err := NewAnalysis().WithWorkdir(d).Read()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", analysis)
	if analysis.Workdir != d {
		t.Errorf("expected workdir %q, got %q", d, analysis.Workdir)
	}
}
