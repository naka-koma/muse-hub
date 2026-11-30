package dummyworker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/nakakoma/muse-hub/internal/asyncjobs"
	"golang.org/x/sys/windows"
)

const (
	workerAnswer    = "answer.txt"
	workerProgress  = "progress.jsonl"
	maxWorkerOutput = 64 * 1024
)

func runProfileWorker(ctx context.Context, parentArg, binary, profile, prompt, model string, extra ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, errors.New("could not locate the worker")
	}
	dir, err := os.MkdirTemp("", "muse-hub-worker-")
	if err != nil {
		return nil, errors.New("could not create the worker directory")
	}
	defer os.RemoveAll(dir)
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, errors.New("could not create the worker input pipe")
	}
	defer writer.Close()
	handle := windows.Handle(reader.Fd())
	if err := windows.SetHandleInformation(handle, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		_ = reader.Close()
		return nil, errors.New("could not prepare the worker input pipe")
	}
	tree, err := startTree(exe, handle, append([]string{parentArg, binary, dir, profile, model}, extra...)...)
	_ = reader.Close()
	if err != nil {
		return nil, errors.New("could not start the worker process tree")
	}
	defer tree.close()
	if parentArg == codexParentArg || parentArg == codexConversationArg {
		halt, done := make(chan struct{}), make(chan struct{})
		go followProgress(ctx, filepath.Join(dir, workerProgress), halt, done)
		defer func() { close(halt); <-done }()
	}
	written := make(chan error, 1)
	go func() {
		_, err := io.WriteString(writer, prompt)
		written <- errors.Join(err, writer.Close())
	}()
	exit, err := tree.wait(ctx)
	if err != nil {
		return nil, err
	}
	if exit == codexRateLimit {
		return nil, errors.New("Codex rate limit (HTTP 429)")
	}
	if exit == workerHistoryUnavailable {
		return nil, asyncjobs.ErrConversationHistory
	}
	if exit != childSucceeded {
		return nil, fmt.Errorf("worker helper exited with status %d", exit)
	}
	if <-written != nil {
		return nil, errors.New("worker did not receive its input")
	}
	return readWorkerAnswer(filepath.Join(dir, workerAnswer))
}

func followProgress(ctx context.Context, path string, halt <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	var offset int64
	buf := make([]byte, maxWorkerOutput)
	read := func() bool {
		file, err := os.Open(path)
		if err != nil {
			return false
		}
		defer file.Close()
		n, err := file.ReadAt(buf, offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return false
		}
		for data := buf[:n]; len(data) != 0; {
			line, rest, ok := bytes.Cut(data, []byte("\n"))
			if !ok {
				break
			}
			offset += int64(len(line) + 1)
			data = rest
			var text string
			if json.Unmarshal(line, &text) == nil {
				asyncjobs.ReportProgress(ctx, text)
			}
		}
		// A JSON-escaped message is smaller than the buffer. Only drain
		// another chunk immediately if this one was full.
		return n == len(buf) && bytes.IndexByte(buf, '\n') >= 0
	}
	for {
		select {
		case <-ticker.C:
			read()
		case <-halt:
			for ctx.Err() == nil && read() {
			}
			return
		case <-ctx.Done():
			return
		}
	}
}

func readWorkerAnswer(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, errors.New("worker did not produce an answer")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxWorkerOutput+1))
	if err != nil || len(data) > maxWorkerOutput {
		return nil, errors.New("could not read the worker answer within its size limit")
	}
	return data, nil
}

func workerInput(arg string) *os.File {
	handle, err := strconv.ParseUint(arg, 10, strconv.IntSize)
	if err != nil || handle == 0 {
		return nil
	}
	return os.NewFile(uintptr(handle), "worker-input")
}
