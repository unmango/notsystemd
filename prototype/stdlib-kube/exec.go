package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strconv"
)

// Channel numbers of v5.channel.k8s.io: the first byte of every message.
const (
	chStdin  = 0
	chStdout = 1
	chStderr = 2
	chStatus = 3
	chClose  = 255 // v5 only: the payload names the channel being closed
)

// Exec runs command in a container and returns its exit code. stdin may be nil.
func (c *Client) Exec(ctx context.Context, pod, container string, command []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	q := url.Values{"command": command, "stdout": {"true"}, "stderr": {"true"}}
	if container != "" {
		q.Set("container", container)
	}
	if stdin != nil {
		q.Set("stdin", "true")
	}
	path := "/api/v1/namespaces/" + c.Namespace + "/pods/" + pod + "/exec"
	ws, err := c.dialWS(ctx, path, q, "v5.channel.k8s.io")
	if err != nil {
		return -1, err
	}
	defer ws.conn.Close()

	if stdin != nil {
		go func() {
			buf := make([]byte, 32<<10)
			buf[0] = chStdin
			for {
				n, err := stdin.Read(buf[1:])
				if n > 0 && ws.write(opBinary, buf[:n+1]) != nil {
					return
				}
				if err != nil {
					ws.write(opBinary, []byte{chClose, chStdin})
					return
				}
			}
		}()
	}
	for {
		msg, err := ws.read()
		if err != nil {
			return -1, fmt.Errorf("exec ended without a status: %w", err)
		}
		if len(msg) == 0 {
			continue
		}
		switch msg[0] {
		case chStdout:
			stdout.Write(msg[1:])
		case chStderr:
			stderr.Write(msg[1:])
		case chStatus:
			return exitCode(msg[1:])
		}
	}
}

// exitCode reads the Status the kubelet sends last. A non-zero exit is a
// Failure whose cause carries the code as a decimal string.
func exitCode(status []byte) (int, error) {
	var s struct {
		Status, Reason, Message string
		Details                 struct {
			Causes []struct{ Reason, Message string }
		}
	}
	if err := json.Unmarshal(status, &s); err != nil {
		return -1, err
	}
	if s.Status == "Success" {
		return 0, nil
	}
	if s.Reason == "NonZeroExitCode" {
		for _, cause := range s.Details.Causes {
			if cause.Reason == "ExitCode" {
				return strconv.Atoi(cause.Message)
			}
		}
	}
	return -1, errors.New(s.Message)
}
