// Package client talks to raitarod over its Unix socket.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"time"

	"raitaro/internal/api"
)

var httpc = &http.Client{
	Timeout: 90 * time.Second,
	Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", api.Socket)
	}},
}

// slow waits as long as the node works: a wallet import moves the whole
// lnd database and must not be cut off by a timeout.
var slow = &http.Client{Transport: httpc.Transport}

// Call sends in (may be nil) and fills out (may be nil).
func Call(method, path string, in, out any) error { return call(httpc, method, path, in, out) }

// CallSlow is Call without a time limit.
func CallSlow(method, path string, in, out any) error { return call(slow, method, path, in, out) }

func call(httpc *http.Client, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, "http://raitaro/api/v1"+path, body)
	if err != nil {
		return err
	}
	res, err := httpc.Do(req)
	if errors.Is(err, os.ErrPermission) {
		return errors.New("no access to the node service; try: sudo raitaro")
	}
	if err != nil {
		return errors.New("the node service is not answering")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		var e api.Error
		if json.NewDecoder(res.Body).Decode(&e) != nil || e.Error == "" {
			return fmt.Errorf("the node service answered %s", res.Status)
		}
		return errors.New(e.Error)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func Status() (s api.Status, err error) { return s, Call("GET", "/status", nil, &s) }
