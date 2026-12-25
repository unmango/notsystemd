package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"time"
)

// pod is the part of a Pod that unit state can be read from.
type pod struct {
	meta
	Status struct {
		Phase             string
		ContainerStatuses []struct {
			Name         string
			Ready        bool
			RestartCount int
			State        struct {
				Waiting    *struct{ Reason string }
				Running    *struct{ StartedAt string }
				Terminated *struct{ ExitCode int }
			}
		}
	}
}

func main() {
	host := flag.String("server", "", "API server host:port; empty reads the in-cluster environment")
	dir := flag.String("sa", saDir, "directory holding token, ca.crt and namespace")
	stale := flag.Duration("stale", 0, "watch: list, wait this long, then watch from the list's now-old resourceVersion")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: stdlib-kube [flags] watch | token | scale DEPLOYMENT N | exec POD CMD... | job NAME IMAGE CMD...")
		flag.PrintDefaults()
	}
	flag.Parse()
	c, err := New(*host, *dir)
	if err != nil {
		fatal(err)
	}
	ctx, args := context.Background(), flag.Args()
	pods := "/api/v1/namespaces/" + c.Namespace + "/pods"
	switch {
	case len(args) == 1 && args[0] == "watch":
		rv := ""
		if *stale > 0 {
			var list meta
			if err := c.do(ctx, "GET", pods, nil, "", nil, &list); err != nil {
				fatal(err)
			}
			rv = list.Metadata.ResourceVersion
			fmt.Println("holding resourceVersion", rv, "for", *stale)
			time.Sleep(*stale)
		}
		fatal(c.Watch(ctx, pods, nil, rv, func(ev Event) error {
			var p pod
			json.Unmarshal(ev.Object, &p)
			state, _ := json.Marshal(p.Status.ContainerStatuses)
			fmt.Println(time.Now().Format(time.TimeOnly), ev.Type, p.Metadata.Name, p.Metadata.ResourceVersion, p.Status.Phase, string(state))
			return nil
		}))
	case len(args) == 1 && args[0] == "token":
		// Two clients poll side by side: one re-reads the token per request,
		// the other is pinned to a copy of the token taken at start.
		first, err := os.ReadFile(c.tokenFile)
		if err != nil {
			fatal(err)
		}
		pinned := *c
		pinned.tokenFile = os.TempDir() + "/pinned-token"
		if err := os.WriteFile(pinned.tokenFile, first, 0o600); err != nil {
			fatal(err)
		}
		for start := time.Now(); ; time.Sleep(30 * time.Second) {
			now, _ := os.ReadFile(c.tokenFile)
			sum := sha256.Sum256(now)
			fmt.Printf("%4.0fs token %x rereading: %v, pinned: %v\n", time.Since(start).Seconds(), sum[:4],
				c.do(ctx, "GET", pods, nil, "", nil, nil), pinned.do(ctx, "GET", pods, nil, "", nil, nil))
		}
	case len(args) == 3 && args[0] == "scale":
		n, err := strconv.Atoi(args[2])
		if err != nil {
			fatal(err)
		}
		previous, err := c.Scale(ctx, args[1], n)
		if err != nil {
			fatal(err)
		}
		fmt.Println("replicas", previous, "->", n)
	case len(args) >= 3 && args[0] == "exec":
		code, err := c.Exec(ctx, args[1], "", args[2:], stdinIfPiped(), os.Stdout, os.Stderr)
		if err != nil {
			fatal(err)
		}
		os.Exit(code)
	case len(args) >= 4 && args[0] == "job":
		code, log, err := c.RunJob(ctx, args[1], args[2], args[3:])
		os.Stdout.Write(log)
		if err != nil {
			fatal(err)
		}
		os.Exit(code)
	default:
		flag.Usage()
		os.Exit(2)
	}
}

// stdinIfPiped leaves stdin out of an exec started from a terminal.
func stdinIfPiped() io.Reader {
	if st, err := os.Stdin.Stat(); err != nil || st.Mode()&os.ModeCharDevice != 0 {
		return nil
	}
	return os.Stdin
}

func fatal(err error) {
	if err == nil || errors.Is(err, errStop) {
		return
	}
	fmt.Fprintln(os.Stderr, "stdlib-kube:", err)
	os.Exit(1)
}
