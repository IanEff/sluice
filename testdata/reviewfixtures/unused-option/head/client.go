// Package fixture is a tiny HTTP fetcher.
package fixture

import (
	"io"
	"net/http"
	"time"
)

// Options configures a Client.
type Options struct {
	BaseURL string
	Timeout time.Duration
}

type Client struct{ opts Options }

func New(opts Options) *Client { return &Client{opts: opts} }

// Get fetches path under the base URL.
func (c *Client) Get(path string) (string, error) {
	resp, err := http.Get(c.opts.BaseURL + path)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}
