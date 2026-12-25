// PROTOTYPE for issue #18: can the kubernetes backend talk to the API server
// with the standard library alone? Throwaway code, never merged to main.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

const saDir = "/var/run/secrets/kubernetes.io/serviceaccount"

type Client struct {
	Host      string // host:port
	Namespace string
	tokenFile string
	http      *http.Client
}

// StatusError is a metav1.Status the API server answered with.
type StatusError struct {
	Code    int    `json:"code"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
}

func (e *StatusError) Error() string { return fmt.Sprintf("%d %s: %s", e.Code, e.Reason, e.Message) }

// New reads the service account directory. host is empty in a pod, where the
// kubelet sets KUBERNETES_SERVICE_HOST.
func New(host, dir string) (*Client, error) {
	if host == "" {
		host = net.JoinHostPort(os.Getenv("KUBERNETES_SERVICE_HOST"), os.Getenv("KUBERNETES_SERVICE_PORT_HTTPS"))
	}
	ca, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		return nil, err
	}
	ns, err := os.ReadFile(filepath.Join(dir, "namespace"))
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(ca)
	return &Client{
		Host:      host,
		Namespace: strings.TrimSpace(string(ns)),
		tokenFile: filepath.Join(dir, "token"),
		http:      &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}},
	}, nil
}

// request reads the token file every time: the kubelet rotates it, and a read
// of a few hundred bytes from tmpfs is cheaper than tracking its expiry.
func (c *Client) request(ctx context.Context, method, path string, q url.Values, contentType string, body io.Reader) (*http.Request, error) {
	token, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "https", Host: c.Host, Path: path, RawQuery: q.Encode()}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return req, nil
}

// statusError turns a non-2xx response into the Status in its body.
func statusError(resp *http.Response) error {
	e := &StatusError{}
	b, _ := io.ReadAll(resp.Body)
	if json.Unmarshal(b, e) != nil || e.Code == 0 {
		e.Code, e.Message = resp.StatusCode, string(b)
	}
	return e
}

// do sends in as JSON and decodes the answer into out. An out of *[]byte takes
// the body as it is, for pods/log.
func (c *Client) do(ctx context.Context, method, path string, q url.Values, contentType string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := c.request(ctx, method, path, q, contentType, body)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return statusError(resp)
	}
	if raw, ok := out.(*[]byte); ok {
		*raw, err = io.ReadAll(resp.Body)
		return err
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
