//go:build !linux

package launcher

import "errors"

const (
	DefaultUIDBase  = 2_000_000_000
	DefaultUIDCount = 65536
	DefaultSocket   = "/run/hyve-launcher/launcher.sock"
)

var errUnsupported = errors.New("per-VM users are only supported on Linux")

// NewIsolated is only available on Linux.
func NewIsolated(base, count uint32) (Launcher, error) {
	return nil, errUnsupported
}

// Client is only available on Linux.
type Client struct{}

func NewClient(path string) *Client         { return &Client{} }
func (*Client) Check() error                { return errUnsupported }
func (*Client) Describe() string            { return "" }
func (*Client) Start(Spec) (Process, error) { return nil, errUnsupported }
