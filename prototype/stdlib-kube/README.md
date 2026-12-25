# PROTOTYPE: a standard-library Kubernetes client

Throwaway code for [issue #18](https://github.com/unmango/notsystemd/issues/18).
It answers one question: can the kubernetes backend do everything the settled decisions need without client-go?
It records no decision and is not meant to merge.

## Run it

```sh
go build -o stdlib-kube ./prototype/stdlib-kube

stdlib-kube watch                          # list and watch pods, resuming after 410 Gone
stdlib-kube -stale 5m watch                # hold a resourceVersion first, to provoke the 410
stdlib-kube token                          # poll with a re-read token beside a pinned one
stdlib-kube scale DEPLOYMENT N             # patch the scale subresource
stdlib-kube exec POD CMD...                # exec over v5.channel.k8s.io; exits with the exit code
stdlib-kube job NAME IMAGE CMD...          # create a Job, wait, print its log, exit with its code
```

In a pod it reads the service account directory and `KUBERNETES_SERVICE_HOST`.
Outside one, pass `-server host:port -sa DIR`, where `DIR` holds `token`, `ca.crt` and `namespace`.

## What was tested

Everything ran against a real API server and kubelet: k3s v1.33.6 on one node, with Docker (cri-dockerd) as the runtime rather than containerd.
Nothing was tested against a fake.

| Part | Result |
| ----------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| List and watch pods | Works. Resuming from an old but still-held version replayed 400 missed events. |
| 410 Gone | Works. After 640 slow pod updates the server answered `too old resource version: 2539 (3141)`; the client listed again and kept watching. |
| Token rotation | Works, in a pod with a 600 second token. The kubelet rotated it at 541 s. The client that re-reads never failed; the one pinned to the first token got `401` from 661 s on. |
| A watch that outlives its token | Works. A watch opened with the first token still delivered events after that token expired. |
| A watch the server ends | Works. With `--min-request-timeout=60` the server closed each watch after about 72 seconds; over 4.5 minutes the client saw all 27 updates and never listed again. |
| Scale | Works. Merge patch on `deployments/scale`, plus the previous count in an annotation on the Deployment. |
| Exec | Works. Exit codes 0, 7 and 127, stdout and stderr on their own channels, a 404 for a missing pod, and 5 MB through stdin and back out byte for byte. |
| Job | Works. Exit codes 0 and 5 with the pod's log, and a 409 for a duplicate name. |

## Size

| File | Lines | Without comments and blanks | What |
| ------------- | ----- | --------------------------- | ------------------------------------------------ |
| `client.go` | 123 | 104 | in-cluster config, token re-read, JSON requests |
| `watch.go` | 110 | 95 | list, watch, 410 and re-watch |
| `ws.go` | 140 | 125 | WebSocket handshake and frames |
| `exec.go` | 96 | 87 | v5 channels and the exit code |
| `workload.go` | 98 | 86 | scale and Job |
| `main.go` | 129 | 120 | the demo CLI, not part of a client |

The client is 567 lines, 497 of them code.
Exec is `ws.go` plus `exec.go`: 236 lines against the 150 estimated.
The WebSocket half alone is 140.

Linking `net/http` and `crypto/tls` into the core binary takes it from 4.08 MB to 5.22 MB, stripped and static.
The research in #13 measured 26.5 MB for a client-go pod lister.

## What was harder than expected

- **410 does not arrive as an HTTP status.** The watch request answers `200`, and the 410 is an `ERROR` event in the stream. A client that only checks the response code never sees it.
- **A relist needs its own signal.** Deletions between the old watch and the new list are never delivered, so the consumer has to drop its state. The prototype sends a `RELIST` event of its own; client-go's informer hides this.
- **The estimate counted the WebSocket and not the protocol on top.** Channels, stdin half-close and the Status parsing are another 96 lines.
- **The exit code is a string inside a Status.** Channel 3 carries `Failure`, reason `NonZeroExitCode`, and the code as decimal text in `details.causes`.
- **Not the WebSocket.** `net/http` returns the connection of a `101` as a writable response body, so the handshake is an ordinary request. Frames, masking, fragments, ping and close worked on the first run, including 64-bit lengths.

## What the prototype leaves out

- Retry and backoff. A failed list or a dropped connection ends `Watch` with an error.
- A terminal for exec: no TTY and no resize channel. The delegated `systemctl` calls need neither.
- Following a Job's log while it runs, and stdin to it (`pods/attach`). The log is read once the Job has finished.
- StatefulSets. The scale path is the same with another resource name.
- Tests. The WebSocket code would want specs against an in-process server before it shipped.
- The SPDY fallback. `v5.channel.k8s.io` over WebSocket needs Kubernetes 1.30 or later on the server.
