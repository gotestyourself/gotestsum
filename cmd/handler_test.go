package cmd

import (
	"bytes"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gotest.tools/gotestsum/internal/junitxml"
	"gotest.tools/gotestsum/internal/text"
	"gotest.tools/gotestsum/testjson"
	"gotest.tools/v3/assert"
	"gotest.tools/v3/assert/cmp"
	"gotest.tools/v3/fs"
	"gotest.tools/v3/golden"
)

func TestPostRunHook(t *testing.T) {
	command := &commandValue{}
	err := command.Set("go run ./testdata/postrunhook/main.go")
	assert.NilError(t, err)

	buf := new(bytes.Buffer)
	opts := &options{
		postRunHookCmd:       command,
		jsonFile:             "events.json",
		jsonFileTimingEvents: "timing.json",
		junitFile:            "junit.xml",
		stdout:               buf,
	}

	t.Setenv("GOTESTSUM_FORMAT", "short")
	t.Setenv("GOTESTSUM_FORMAT_ICONS", "default")

	exec := newExecFromTestData(t)
	err = postRunHook(opts, exec)
	assert.NilError(t, err)

	actual := text.ProcessLines(t, buf, func(line string) string {
		if strings.HasPrefix(line, "GOTESTSUM_ELAPSED=0.0") &&
			strings.HasSuffix(line, "s") {
			i := strings.Index(line, "=")
			return line[:i] + "=0.000s"
		}
		return line
	})
	golden.Assert(t, actual, "post-run-hook-expected")
}

func newExecFromTestData(t *testing.T) *testjson.Execution {
	t.Helper()
	f, err := os.Open("../testjson/testdata/input/go-test-json.out")
	assert.NilError(t, err)
	defer f.Close() //nolint:errcheck

	exec, err := testjson.ScanTestOutput(testjson.ScanConfig{
		Stdout: f,
		Stderr: strings.NewReader(""),
	})
	assert.NilError(t, err)
	return exec
}

type bufferCloser struct {
	bytes.Buffer
}

func (bufferCloser) Close() error { return nil }

func (bufferCloser) Sync() error { return nil }

func TestEventHandler_Event_WithMissingActionFail(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "no")

	buf := new(bufferCloser)
	errBuf := new(bytes.Buffer)
	format := testjson.NewEventFormatter(errBuf, "testname", testjson.FormatOptions{})

	source := golden.Get(t, "../../testjson/testdata/input/go-test-json-missing-test-fail.out")
	cfg := testjson.ScanConfig{
		Stdout:  bytes.NewReader(source),
		Handler: &eventHandler{jsonFile: buf, formatter: format},
	}
	_, err := testjson.ScanTestOutput(cfg)
	assert.NilError(t, err)

	assert.Equal(t, buf.String(), string(source))
	// confirm the artificial event was sent to the handler by checking the output
	// of the formatter.
	golden.Assert(t, errBuf.String(), "event-handler-missing-test-fail-expected")
}

func TestEventHandler_Event_MaxFails(t *testing.T) {
	format := testjson.NewEventFormatter(io.Discard, "testname", testjson.FormatOptions{})

	source := golden.Get(t, "../../testjson/testdata/input/go-test-json.out")
	cfg := testjson.ScanConfig{
		Stdout:  bytes.NewReader(source),
		Handler: &eventHandler{formatter: format, maxFails: 2},
	}

	_, err := testjson.ScanTestOutput(cfg)
	assert.Error(t, err, "ending test run because max failures was reached")
}

func TestNewEventHandler_CreatesDirectory(t *testing.T) {
	dir := fs.NewDir(t, t.Name())
	jsonFile := filepath.Join(dir.Path(), "new-path", "log.json")

	opts := &options{
		stdout:   new(bytes.Buffer),
		format:   "testname",
		jsonFile: jsonFile,
	}
	_, err := newEventHandler(opts)
	assert.NilError(t, err)

	_, err = os.Stat(jsonFile)
	assert.NilError(t, err)
}

func TestWriteJunitFile_CreatesDirectory(t *testing.T) {
	dir := fs.NewDir(t, t.Name())
	junitFile := filepath.Join(dir.Path(), "new-path", "junit.xml")

	opts := &options{
		junitFile:                    junitFile,
		junitTestCaseClassnameFormat: &junitFieldFormatValue{},
		junitTestSuiteNameFormat:     &junitFieldFormatValue{},
	}
	exec := &testjson.Execution{}
	err := writeJUnitFile(opts, exec)
	assert.NilError(t, err)

	_, err = os.Stat(junitFile)
	assert.NilError(t, err)
}

func TestWriteJunitFile_FilterFailureOutput(t *testing.T) {
	const events = `{"Action":"run","Package":"p","Test":"TestCreate"}
{"Action":"output","Package":"p","Test":"TestCreate","OutputType":"frame","Output":"=== RUN   TestCreate\n"}
{"Action":"output","Package":"p","Test":"TestCreate","Output":"setup log\n"}
{"Action":"output","Package":"p","Test":"TestCreate","OutputType":"error","Output":"creation failed\n"}
{"Action":"output","Package":"p","Test":"TestCreate","OutputType":"error-continue","Output":"    invalid value\n"}
{"Action":"fail","Package":"p","Test":"TestCreate"}
{"Action":"run","Package":"p","Test":"TestLegacy"}
{"Action":"output","Package":"p","Test":"TestLegacy","Output":"only available failure detail\n"}
{"Action":"fail","Package":"p","Test":"TestLegacy"}
{"Action":"fail","Package":"p"}`
	const failure = "creation failed\n    invalid value\n"
	const full = "=== RUN   TestCreate\nsetup log\n" + failure
	t.Setenv("GOVERSION", "go1.27.4")
	for _, tc := range []struct {
		name       string
		flags      []string
		wantBody   string
		wantStdout string
	}{
		{name: "default", wantBody: full},
		{
			name:       "filtered",
			flags:      []string{"--junitfile-filter-failure-output"},
			wantBody:   failure,
			wantStdout: full,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "junit.xml")
			flags, opts := setupFlags("gotestsum")
			assert.NilError(t, flags.Parse(append([]string{"--junitfile", file}, tc.flags...)))
			exec, err := testjson.ScanTestOutput(testjson.ScanConfig{
				Stdout: strings.NewReader(events),
			})
			assert.NilError(t, err)
			assert.NilError(t, writeJUnitFile(opts, exec))

			data, err := os.ReadFile(file)
			assert.NilError(t, err)
			var report struct {
				Suites []struct {
					Cases []junitxml.JUnitTestCase `xml:"testcase"`
				} `xml:"testsuite"`
			}
			assert.NilError(t, xml.Unmarshal(data, &report))
			assert.Equal(t, len(report.Suites), 1)
			cases := report.Suites[0].Cases
			assert.Equal(t, len(cases), 2)
			assert.Equal(t, cases[0].Name, "TestCreate")
			assert.Equal(t, cases[0].Failure.Contents, tc.wantBody)
			assert.Equal(t, cases[0].SystemOut, tc.wantStdout)
			assert.Equal(t, cases[1].Name, "TestLegacy")
			assert.Equal(t, cases[1].Failure.Contents, "only available failure detail\n")
			assert.Equal(t, cases[1].SystemOut, "")
		})
	}
}

func TestScanTestOutput_TestTimeoutPanicRace(t *testing.T) {
	run := func(t *testing.T, name string) {
		format := testjson.NewEventFormatter(io.Discard, "testname", testjson.FormatOptions{})

		source := golden.Get(t, "input/go-test-json-"+name+".out")
		cfg := testjson.ScanConfig{
			Stdout:  bytes.NewReader(source),
			Handler: &eventHandler{formatter: format},
		}
		exec, err := testjson.ScanTestOutput(cfg)
		assert.NilError(t, err)

		out := new(bytes.Buffer)
		testjson.PrintSummary(out, exec, testjson.SummarizeAll)

		actual := text.ProcessLines(t, out, text.OpRemoveSummaryLineElapsedTime)
		golden.Assert(t, actual, "expected/"+name+"-summary")

		var buf bytes.Buffer
		err = junitxml.Write(&buf, exec, junitxml.Config{})
		assert.NilError(t, err)

		assert.Assert(t, cmp.Contains(buf.String(), "panic: test timed out"))
	}

	testCases := []string{
		"panic-race-1",
		"panic-race-2",
	}

	for _, tc := range testCases {
		t.Run(tc, func(t *testing.T) {
			run(t, tc)
		})
	}
}

// Tests output when a package fails to build because of a compilation error
// and no tests are run in the package.
func TestEventHandler_TestBuildFail(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "no")

	buf := new(bufferCloser)
	errBuf := new(bytes.Buffer)
	format := testjson.NewEventFormatter(errBuf, "testname", testjson.FormatOptions{})

	source := golden.Get(t, "input/go-test-build-failed.out")
	cfg := testjson.ScanConfig{
		Stdout:  bytes.NewReader(source),
		Handler: &eventHandler{jsonFile: buf, formatter: format},
	}
	exec, err := testjson.ScanTestOutput(cfg)
	assert.NilError(t, err)

	out := new(bytes.Buffer)
	testjson.PrintSummary(out, exec, testjson.SummarizeAll)

	actual := text.ProcessLines(t, out, text.OpRemoveSummaryLineElapsedTime)
	golden.Assert(t, actual, "expected/build-fail-expected")
}

// Tests output when a package fails to build because of a compilation error
// due to syntax errors and the like.
func TestEventHandler_SetupFail(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "no")

	buf := new(bufferCloser)
	errBuf := new(bytes.Buffer)
	format := testjson.NewEventFormatter(errBuf, "testname", testjson.FormatOptions{})

	source := golden.Get(t, "input/go-test-setup-failed.out")
	cfg := testjson.ScanConfig{
		Stdout:  bytes.NewReader(source),
		Handler: &eventHandler{jsonFile: buf, formatter: format},
	}
	exec, err := testjson.ScanTestOutput(cfg)
	assert.NilError(t, err)

	out := new(bytes.Buffer)
	testjson.PrintSummary(out, exec, testjson.SummarizeAll)

	actual := text.ProcessLines(t, out, text.OpRemoveSummaryLineElapsedTime)
	golden.Assert(t, actual, "expected/setup-fail-expected")
}
