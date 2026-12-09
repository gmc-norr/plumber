package plumber

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"
)

// MaxScanTokenSize is the maximum size of a line of output, in bytes,
// that will be accepted when scanning logs.
const MaxScanTokenSize = 8 * 1024 * 1024

// AnsiRegexp is a regular expression matching ANSI escape codes,
// taken from the package stripansi: https://github.com/acarl005/stripansi
var AnsiRegexp = regexp.MustCompile("[\u001B\u009B][[\\]()#;?]*(?:(?:(?:[a-zA-Z\\d]*(?:;[a-zA-Z\\d]*)*)?\u0007)|(?:(?:\\d{1,4}(?:;\\d{0,4})*)?[\\dA-PRZcf-ntqry=><~]))")

// StripAnsi strips ANSI escape codes from a string.
func StripAnsi(s string) string {
	return AnsiRegexp.ReplaceAllString(s, "")
}

// ValidPipelineName checks that the name of a pipeline is valid. It should be on the form
// <org>/<repo> and there can be one and only one "/" in the name. Spaces in the organisation
// or pipeline name are not allowed. Returns true if these conditions are fulfilled, otherwise
// false.
func ValidPipelineName(name string) bool {
	frags := strings.Split(name, "/")
	if len(frags) != 2 {
		return false
	}
	if strings.Count(frags[0], " ") != 0 {
		return false
	}
	if strings.Count(frags[1], " ") != 0 {
		return false
	}
	return true
}

type PipelineRunError struct {
	Log []string
	Err error
}

func (err PipelineRunError) Error() string {
	return err.Err.Error()
}

// Pipeline represents a pipeline as the name of the repo (<org>/<pipeline>), as well as
// organisation and pipeline separately.
type Pipeline struct {
	Organisation string `json:"organisation"`
	Pipeline     string `json:"pipeline"`
	Revision     string `json:"revision"`
	Repo         string `json:"repo"`
}

func (p *Pipeline) UnmarshalYAML(value *yaml.Node) error {
	pipeline, err := ParsePipelineName(value.Value)
	*p = pipeline
	return err
}

func (p Pipeline) MarshalYAML() (interface{}, error) {
	return p.Repo, nil
}

// String representation of Pipeline name. The representation is on the form <org>-<repo>, and
// is useful for e.g. paths.
func (n Pipeline) String() string {
	return fmt.Sprintf("%s-%s", n.Organisation, n.Pipeline)
}

// ParsePipelineName parses a repository string (i.e. <org>/<pipeline>) and returns a new
// PipelineName. If the name is invalid or the parsing otherwise fails, error is non-nil.
func ParsePipelineName(name string) (Pipeline, error) {
	pn := Pipeline{Repo: name}
	if !ValidPipelineName(name) {
		return pn, fmt.Errorf("invalid pipeline name: %q", name)
	}

	nameFrags := strings.Split(name, "/")
	if len(nameFrags) != 2 {
		return pn, fmt.Errorf("expected two fragments, got %d", len(nameFrags))
	}
	pn.Organisation = nameFrags[0]
	pn.Pipeline = nameFrags[1]

	return pn, nil
}

// SnakemakePipeline represents a Snakemake pipeline.
type SnakemakePipeline struct {
	PlumberFile
	Env        map[string]string
	Workdir    string
	Path       string
	Downloaded bool
	Installed  bool
}

// NewSnakemakePipeline creates a new Snakemake pipeline.
func NewSnakemakePipeline(plumberFile PlumberFile) SnakemakePipeline {
	if !plumberFile.singlePipeline() {
		slog.Warn("plumberfile is not for a single pipeline, first pipline definition will be used")
	}
	p := SnakemakePipeline{
		PlumberFile: plumberFile,
		Env:         make(map[string]string, 0),
	}
	if len(p.Pipelines) > 0 && p.PlumberFile.Pipelines[0].Environment != nil {
		p.Env = p.PlumberFile.Pipelines[0].Environment
	}
	return p
}

func (p *SnakemakePipeline) IsDownloaded() bool {
	if _, err := os.Stat(p.Path); os.IsNotExist(err) {
		return false
	}
	return true
}

func (p *SnakemakePipeline) Download() (err error) {
	if p.IsDownloaded() {
		p.Downloaded = true
		return nil
	}
	if p.Path == "" {
		return fmt.Errorf("pipeline path is missing")
	}
	cmd := exec.Command(
		"git", "clone",
		fmt.Sprintf(
			"https://github.com/%s",
			p.Pipelines[0].Pipeline.Repo,
		),
		p.Path,
	)

	defer func() {
		if err != nil {
			if info, err := os.Stat(p.Path); err == nil && info.IsDir() {
				slog.Info("cleaning up potentially broken pipeline install", "path", p.Path)
				err := os.RemoveAll(p.Path)
				if err != nil {
					slog.Error("failed to clean up pipeline, do it manually", "path", p.Path)
				}
			}
		}
	}()

	slog.Info("downloading pipeline", "cmd", cmd.Args)
	var errBuffer bytes.Buffer
	cmd.Stderr = &errBuffer
	err = cmd.Run()
	if err != nil {
		return fmt.Errorf("download failed: %s, %w", errBuffer.String(), err)
	}

	cmd = exec.Command("git", "checkout", p.Pipelines[0].Version)
	errBuffer.Reset()
	cmd.Stderr = &errBuffer
	cmd.Dir = p.Path
	slog.Info("checking out version", "cmd", cmd.Args)
	err = cmd.Run()
	if err != nil {
		return fmt.Errorf("checkout failed: %s, %w", errBuffer.String(), err)
	}
	p.Downloaded = true
	return nil
}

// Install installs the dependencies for a snakemake pipeline. This requires that the
// pipeline either has a `pyproject.toml` that is compatible with pip, or that it has
// a `requirements.txt`. In the case it has both of these files, it will prioritise
// `pyproject.toml` and will not attempt to use `requirements.txt` if the install would
// fail. It returns a non-nil error if the installation command returns a non-zero exit
// code, and otherwise `nil`.
//
// The environment used for the installation is controlled by the environment variables
// defined in [SnakemakePipeline].
func (p *SnakemakePipeline) Install() error {
	if !p.Downloaded {
		return fmt.Errorf("pipeline has not been downloaded")
	}
	var cmd *exec.Cmd
	if _, err := os.Stat(filepath.Join(p.Path, "pyproject.toml")); err == nil {
		slog.Debug("found pyproject.toml, installing directly")
		cmd = exec.Command("python", "-m", "pip", "install", ".")
	} else {
		slog.Debug("installing from requirements file")
		cmd = exec.Command("python", "-m", "pip", "install", "-r", "requirements.txt")
	}
	cmd.Dir = p.Path
	for k, v := range p.Env {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", k, v))
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	slog.Info("installing pipeline", "cmd", cmd.Args, "env", cmd.Env, "workdir", cmd.Dir)
	if err := cmd.Start(); err != nil {
		return err
	}
	outScanner := bufio.NewScanner(io.MultiReader(stdout, stderr))
	outScanner.Buffer(make([]byte, 0, bufio.MaxScanTokenSize), MaxScanTokenSize)
	for outScanner.Scan() {
		slog.Debug("install", "output", outScanner.Text())
	}
	if err := outScanner.Err(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("install output scanner: %w", err)
	}

	if err := cmd.Wait(); err != nil {
		return err
	}

	p.Installed = true
	return nil
}

// SetEnv sets environment variables that should be accessible when running a Nextflow pipeline.
func (p *SnakemakePipeline) SetEnv(key, value string) {
	p.Env[key] = value
}

type LogWriter struct {
	logger *slog.Logger
	level  slog.Level
}

func NewLogWriter(logger *slog.Logger, level slog.Level) LogWriter {
	return LogWriter{
		logger: logger,
		level:  level,
	}
}

func (w LogWriter) Write(b []byte) (n int, err error) {
	for line := range strings.SplitSeq(string(b), "\n") {
		if strings.TrimSpace(line) != "" {
			w.logger.Log(context.TODO(), w.level, line)
		}
	}
	return len(b), nil
}

// Run a Snakemake pipeline
func (p *SnakemakePipeline) Run(ctx context.Context, profileName string, extraArgs []string) error {
	if profileName == "" {
		return fmt.Errorf("missing profile")
	}
	slog.Debug("starting snakemake execution")
	var availableProfiles []string
	var profileConfig *Profile
	for _, p := range p.Profiles() {
		availableProfiles = append(availableProfiles, p.Name)
		if p.Name == profileName {
			profileConfig = &p
		}
	}
	if profileConfig == nil {
		return fmt.Errorf("profile not found: %s, available profiles: %v", profileName, availableProfiles)
	}
	configs := append(p.ConfigFiles(), profileConfig.ConfigFiles...)
	args := []string{
		"-s", "$PLUMBER_PIPELINE_HOME/workflow/Snakefile",
		"--profile", profileConfig.Profile,
		"--configfiles",
	}
	args = append(args, configs...)
	args = append(args, p.Args()...)
	args = append(args, extraArgs...)

	cmd := exec.CommandContext(ctx, "snakemake", args...)
	cmd.WaitDelay = 1 * time.Minute
	cmd.Cancel = func() error {
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	if p.Workdir != "" {
		slog.Debug("setting working directory", "path", p.Workdir)
		cmd.Dir = p.Workdir
	}

	for k, v := range p.Env {
		cmd.Env = append(cmd.Env, fmt.Sprintf("%s=%s", k, v))
		if err := os.Setenv(k, v); err != nil {
			return err
		}
	}

	for i, arg := range cmd.Args {
		cmd.Args[i] = os.ExpandEnv(arg)
	}

	return run(cmd, 10, MaxScanTokenSize)
}

// Cleanup removes intermediate files from previous runs. Currently does nothing for Snakemake pipelines.
func (p SnakemakePipeline) Cleanup() error {
	return nil
}

// NextflowPipeline represents a Nextflow pipeline.
type NextflowPipeline struct {
	// The config for the pipeline
	PlumberFile
	Env     map[string]string
	Workdir string
}

// NewNextflowPipeline creates a new Nextflow pipeline.
func NewNextflowPipeline(plumberFile PlumberFile) NextflowPipeline {
	p := NextflowPipeline{
		PlumberFile: plumberFile,
		Env:         make(map[string]string, 0),
	}
	if len(p.Pipelines) > 0 && p.PlumberFile.Pipelines[0].Environment != nil {
		p.Env = p.PlumberFile.Pipelines[0].Environment
	}
	return p
}

// SetEnv sets environment variables that should be accessible when running a Nextflow pipeline.
func (p *NextflowPipeline) SetEnv(key, value string) {
	p.Env[key] = value
}

type LineBuffer struct {
	Capacity int
	Lines    []string
	mu       sync.Mutex
}

func NewLineBuffer(capacity int) LineBuffer {
	return LineBuffer{
		Capacity: capacity,
		Lines:    make([]string, 0, capacity),
	}
}

func (l *LineBuffer) Add(line string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.Lines) == l.Capacity {
		l.Lines = l.Lines[1:]
	}
	l.Lines = append(l.Lines, line)
}

// Run a nextflow pipeline.
func (p *NextflowPipeline) Run(ctx context.Context, profile string, extraArgs []string) error {
	slog.Info("starting pipeline execution")
	slog.Debug("settings", "plumber file", p.PlumberFile)
	var args []string
	for _, configFile := range p.ConfigFiles() {
		args = append(args, "-c", configFile)
	}
	for _, profileFile := range p.Profiles() {
		args = append(args, "-c", profileFile.Path)
	}

	args = append(
		args,
		"run",
		p.Pipelines[0].Pipeline.Repo,
		"-r",
		p.Pipelines[0].Version,
		"-ansi-log", "false",
	)

	for _, paramsFile := range p.ParamFiles() {
		args = append(args, "-params-file", paramsFile)
	}
	if profile != "" {
		args = append(args, "-profile")
		args = append(args, profile)
	}
	args = append(args, extraArgs...)

	cmd := exec.CommandContext(ctx, "nextflow", args...)
	cmd.WaitDelay = 1 * time.Minute
	cmd.Cancel = func() error {
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	// The process environments can be poisoned by TMP and TMPDIR on the system, even
	// if apptainer is run with --cleanenv. This can result in files being written in
	// locations that aren't mounted for the container. Unsetting these will let
	// nextflow handle this for us, and this has never not worked in my experience.
	for _, v := range []string{"TMP", "TMPDIR"} {
		if err := os.Unsetenv(v); err != nil {
			slog.Warn("unable to unset environment variable for nextflow", "name", v, "error", err)
		}
	}
	cmd.Env = os.Environ()
	for key, value := range p.Env {
		slog.Debug("setting command environment", "key", key, "value", value)
		cmd.Env = append(cmd.Env, fmt.Sprintf(`%s=%s`, key, value))
	}
	if p.Workdir != "" {
		cmd.Dir = p.Workdir
	}

	return run(cmd, 10, MaxScanTokenSize)
}

// Cleanup removes intermediate files from previous executions.
func (p *NextflowPipeline) Cleanup() error {
	workPath := filepath.Join(p.Workdir, "work")
	info, err := os.Stat(workPath)
	if err != nil {
		return fmt.Errorf("error checking work directory %s: %w", workPath, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("not a directory: %s", workPath)
	}
	if err := os.RemoveAll(workPath); err != nil {
		return fmt.Errorf("failed to delete work directory: %w", err)
	}
	return nil
}

// run runs a command and collects the last `n` log lines. If the execution
// fails, a `PipelineRunError` is returned with the error that triggered the
// failure, as well as the last `n` lines of the log.
//
// `maxScanTokenSize` determines the maximum size of the buffer when reading
// output from the pipline. Any longer and an error will be returned and the
// pipeline process will be killed. Any value less than `bufio.MaxScanTokenSize`
// is effectively ignored.
func run(cmd *exec.Cmd, n int, maxScanTokenSize int) error {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}

	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}

	slog.Debug("executing command", "cmd", cmd.String(), "env", cmd.Env)
	if err := cmd.Start(); err != nil {
		return err
	}

	logTail := NewLineBuffer(n)

	stdoutErr := scanLog("stdout", cmd, &logTail, stdout, maxScanTokenSize)
	stderrErr := scanLog("stderr", cmd, &logTail, stderr, maxScanTokenSize)

	var scannerErrors []error
	for stdoutErr != nil && stderrErr != nil {
		select {
		case err := <-stdoutErr:
			scannerErrors = append(scannerErrors, err)
			stdoutErr = nil
		case err := <-stderrErr:
			scannerErrors = append(scannerErrors, err)
			stderrErr = nil
		}
	}

	if err := errors.Join(scannerErrors...); err != nil {
		_ = cmd.Wait()
		return err
	}

	if err := cmd.Wait(); err != nil {
		return PipelineRunError{
			Err: err,
			Log: logTail.Lines,
		}
	}
	return nil
}

func scanLog(name string, cmd *exec.Cmd, logTail *LineBuffer, r io.Reader, maxScanTokenSize int) chan error {
	errc := make(chan error, 1)
	go func() {
		defer close(errc)
		stderrScanner := bufio.NewScanner(r)
		stderrScanner.Buffer(make([]byte, 0, bufio.MaxScanTokenSize), maxScanTokenSize)
		for stderrScanner.Scan() {
			t := StripAnsi(strings.TrimSpace(stderrScanner.Text()))
			if t == "" {
				continue
			}
			logTail.Add(t)
			slog.Info("pipeline output", "stderr", t)
		}
		if err := stderrScanner.Err(); err != nil {
			errc <- fmt.Errorf("%s scanner: %w", name, err)
			_ = cmd.Process.Kill()
		}
	}()
	return errc
}
