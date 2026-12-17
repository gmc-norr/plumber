package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gmc-norr/plumber"
	"github.com/google/uuid"
	"github.com/rogpeppe/go-internal/testscript"
	"github.com/spf13/cobra"
)

// replaceCmd is a testscript command used to replace a string in a file with
// a specified value. The value can be an environment variable.
func replaceCmd(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 3 {
		ts.Fatalf("usage: replace OLD NEW FILE")
	}
	updated := strings.ReplaceAll(ts.ReadFile(args[2]), args[0], args[1])
	ts.Check(os.WriteFile(args[2], []byte(updated), 0o644))
}

func runTestscript(t *testing.T, script string) {
	configHome := t.TempDir()
	cacheHome := t.TempDir()
	workdir := t.TempDir()
	testscript.Run(t, testscript.Params{
		Files: []string{script},
		Setup: func(e *testscript.Env) error {
			e.Setenv("PLUMBER_CONFIG_HOME", configHome)
			e.Setenv("PLUMBER_CACHE_HOME", cacheHome)
			e.Setenv("PLUMBER_WORKDIR", workdir)
			e.Setenv("PLUMBER_ANALYSIS_ID", uuid.NewString())
			e.Setenv("PLUMBER_ANALYSIS_FILE_VERSION", fmt.Sprintf("%d", plumber.AnalysisFileVersion))
			return nil
		},
		Cmds: map[string]func(ts *testscript.TestScript, neg bool, args []string){
			"replace": replaceCmd,
		},
	})
}

func TestRun(t *testing.T) {
	runTestscript(t, "testdata/run.txtar")
}

func TestRunNextflow(t *testing.T) {
	runTestscript(t, "testdata/run_nextflow.txtar")
}

func TestRunSnakemake(t *testing.T) {
	runTestscript(t, "testdata/run_snakemake.txtar")
}

func TestRunMoved(t *testing.T) {
	runTestscript(t, "testdata/run_moved.txtar")
}

func runInTempdir(t *testing.T, cmd *cobra.Command, args []string) (string, string, string, error) {
	tmp := t.TempDir()
	return run(t, tmp, cmd, args)
}

func run(t *testing.T, dir string, cmd *cobra.Command, args []string) (string, string, string, error) {
	args = append(args, "-d", dir)
	cmd.SetArgs(args)

	var outbuf, errbuf bytes.Buffer
	cmd.SetOut(&outbuf)
	cmd.SetErr(&errbuf)

	t.Logf("cmdline: %v", args)

	err := cmd.Execute()

	return dir, outbuf.String(), errbuf.String(), err
}

// Test that `hydra run` downloads the config and outputs `.plumber-analysis.json`
func TestHydraRunAnalyisFile(t *testing.T) {
	v := newTestViper(t)
	cmd := NewRootCmd(v)
	wd, _, _, err := runInTempdir(t, cmd, []string{"hydra", "run", "genomic-medicine-sweden/Twist_Solid", "--version", "v0.23.0", "-l", "debug", "--profile", "slurm_hg19_research"})
	if err == nil {
		t.Error("expected execution to fail but it didn't")
	}

	_, err = findPlumberFile(v)
	if err != nil {
		t.Error(err)
	}

	analysisFilePath := filepath.Join(wd, `.plumber-analysis.json`)
	if _, err := os.Stat(analysisFilePath); err != nil {
		t.Error(err)
	}

	if _, err := os.Stat(analysisFilePath); err != nil {
		t.Error(err)
	}
}

func TestRunWebhooks(t *testing.T) {
	v := newTestViper(t)
	v.Set("webhook-url", "https://example.com")
	v.Set("webhook-api-key", "api-key=thisissecret")

	cmd := NewRootCmd(v)

	_, _, se, err := runInTempdir(t, cmd, []string{"run", "nf-core/raredisease", "--version", "2.4.0"})
	strings.Contains(se, "msg=webhook url=https://example.com")

	if err == nil {
		t.Error("expected command to fail")
	}
}

func TestRunWebhooksInvalidApiKeyFormat(t *testing.T) {
	v := newTestViper(t)
	v.Set("webhook-url", "https://example.com")
	v.Set("webhook-api-key", "thisissecret")

	cmd := NewRootCmd(v)

	_, _, se, err := runInTempdir(t, cmd, []string{"run", "nf-core/raredisease", "--version", "2.4.0"})
	strings.Contains(se, "invalid api key format")

	if err == nil {
		t.Error("expected command to fail")
	}
}
