package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
)

type serviceRequest struct {
	ID        int    `json:"id"`
	Operation string `json:"operation"`
	Input     form   `json:"input"`
}

type serviceResponse struct {
	ID    int       `json:"id"`
	State *syncView `json:"state,omitempty"`
	Error string    `json:"error,omitempty"`
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	reply := json.NewEncoder(os.Stdout)
	config, err := readSettings()
	if err != nil {
		_ = reply.Encode(serviceResponse{Error: err.Error()})
		return
	}
	service, closeService, err := newService(ctx, config)
	if err != nil {
		_ = reply.Encode(serviceResponse{Error: err.Error()})
		return
	}
	defer closeService()

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 4096), 64<<10)
	lines := make(chan []byte)
	go func() {
		defer close(lines)
		for scanner.Scan() {
			line := append([]byte(nil), scanner.Bytes()...)
			select {
			case lines <- line:
			case <-ctx.Done():
				return
			}
		}
	}()
	if err := reply.Encode(serviceResponse{}); err != nil {
		return
	}
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				return
			}
			var request serviceRequest
			if err := json.Unmarshal(line, &request); err != nil {
				_ = reply.Encode(serviceResponse{Error: "无法读取桌面端请求"})
				continue
			}
			result := serviceResponse{ID: request.ID}
			switch request.Operation {
			case "quit":
				_ = reply.Encode(result)
				return
			case "state":
				result.State, err = service.state(ctx)
			default:
				err = service.perform(ctx, request.Operation, request.Input)
			}
			if err != nil {
				result.Error = err.Error()
			}
			if err := reply.Encode(result); err != nil {
				return
			}
		case <-ctx.Done():
			return
		case <-service.core.done:
			_ = reply.Encode(serviceResponse{Error: "同步组件已停止，请重启应用"})
			return
		}
	}
}

func bundledEngine() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(self), "syncthing"), nil
}

func openFolder(path string) error {
	return exec.Command("/usr/bin/open", path).Run()
}

func hideConsole(*exec.Cmd) {}

func lockProfile(path string) (func(), error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}
