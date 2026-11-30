// Copyright 2026 atframework
//
// Process management shared by the two runners (pair and multinode): starting role processes
// with their logs, waiting with a timeout, stopping them, and the memory guard.

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// child is one role process started by a runner.
type child struct {
	name    string
	cmd     *exec.Cmd
	waitCh  chan error
	exited  atomic.Bool
	logFile *os.File
}

// startChild starts the role process with its output appended to logFile (nil = discard).
func startChild(exe, name string, args []string, env []string, logFile *os.File) (*child, error) {
	cmd := exec.Command(exe, args...)
	cmd.Env = env
	if logFile != nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", name, err)
	}
	c := &child{name: name, cmd: cmd, waitCh: make(chan error, 1), logFile: logFile}
	go func() {
		err := cmd.Wait()
		c.exited.Store(true)
		c.waitCh <- err
	}()
	return c, nil
}

// exitCodeOf extracts the exit code from the error of Wait; -1 when the process was signaled
// or did not exit.
func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode()
	}
	return -1
}

// wait blocks until the process exits or the timeout passes. It reports whether the process
// exited and the error Wait returned (nil for exit code 0).
func (c *child) wait(timeout time.Duration) (bool, error) {
	select {
	case err := <-c.waitCh:
		return true, err
	case <-time.After(timeout):
		return false, nil
	}
}

// signal sends a signal to the process, ignoring one that has already exited.
func (c *child) signal(signal os.Signal) {
	if c.cmd.Process != nil {
		_ = c.cmd.Process.Signal(signal)
	}
}

// stop terminates the process: SIGTERM first, so that the role still writes its report, then
// SIGKILL after grace. Where SIGTERM is not available the process is killed at once.
// It returns once the process is gone.
func (c *child) stop(grace time.Duration) {
	if err := c.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		_ = c.cmd.Process.Kill()
	} else if exited, _ := c.wait(grace); exited {
		return
	} else if c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	_, _ = c.wait(10 * time.Second)
}

// alive tells whether the process is still running. It does not probe the process, which
// only works on Unix; it reads the flag the waiting goroutine sets when Wait returns.
func (c *child) alive() bool {
	return !c.exited.Load()
}

// closeLog releases the log file the child wrote to.
func (c *child) closeLog() {
	if c.logFile != nil {
		c.logFile.Close()
		c.logFile = nil
	}
}

// appendLog opens path for appending, next to the files a former run left.
func appendLog(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open the log %s: %w", path, err)
	}
	return file, nil
}

// writeJSONFile writes value as indented JSON to path.
func writeJSONFile(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// readJSONFile parses the JSON file at path into value.
func readJSONFile(path string, value any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
}

// memAvailableMB returns the memory the kernel can hand out before it has to reclaim, from
// MemAvailable of /proc/meminfo. Where /proc is not available every value passes the guard.
func memAvailableMB() int64 {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 1 << 30
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "MemAvailable:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			kb, err := strconv.ParseInt(fields[1], 10, 64)
			if err == nil {
				return kb / 1024
			}
		}
	}
	return 1 << 30
}

// runnerOptions are the settings both runners share.
type runnerOptions struct {
	exe        string        // the benchmark binary, the running one by default
	outDir     string        // result root, one sub-directory per run
	duration   time.Duration // flood time of one run
	env        []string      // extra environment of every child, "NAME=value"
	sendBuffer uint64        // send buffer limit of a sender in bytes, 0 = the default of 8 MB
	force      bool          // run combinations again whose results are complete
	minAvailMB int64         // stop the senders of a run when less memory than this is available
	dryRun     bool          // list the runs without starting anything
	log        *log.Logger
}

// childEnv is the environment of a role process: this process' plus the extra variables.
func (r runnerOptions) childEnv(extra ...string) []string {
	env := os.Environ()
	return append(env, append(append([]string(nil), r.env...), extra...)...)
}

func (r runnerOptions) printf(format string, args ...any) {
	if r.log != nil {
		r.log.Printf(format, args...)
	}
}

// resolveExe returns the path of the benchmark binary to start.
func resolveExe(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate the benchmark binary: %w", err)
	}
	return exe, nil
}

// copyFile copies src to dst, replacing dst.
func copyFile(dst, src string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, in)
	return err
}

// runDirPath joins the result root and the name of a run.
func runDirPath(root, name string) string {
	return filepath.Join(root, name)
}

// removeStale clears the outputs of a former run of the directory.
func removeStale(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}
