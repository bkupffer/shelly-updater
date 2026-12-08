// Package shelly talks to Gen2+ Shelly devices over their local HTTP RPC API.
package shelly

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// DeviceInfo is the answer of GET /shelly (same as Shelly.GetDeviceInfo).
type DeviceInfo struct {
	Name    *string `json:"name"`
	ID      string  `json:"id"`
	MAC     string  `json:"mac"`
	Model   string  `json:"model"`
	Gen     int     `json:"gen"`
	FwID    string  `json:"fw_id"`
	Ver     string  `json:"ver"`
	App     string  `json:"app"`
	AuthEn  bool    `json:"auth_en"`
	Profile string  `json:"profile,omitempty"`
}

// Client is a small Shelly RPC client.
type Client struct {
	HTTP *http.Client
}

// NewClient returns a client with the given request timeout.
func NewClient(timeout time.Duration) *Client {
	return &Client{HTTP: &http.Client{Timeout: timeout}}
}

// GetInfo reads GET http://host/shelly. It returns an error for Gen1 devices.
func (c *Client) GetInfo(ctx context.Context, host string) (*DeviceInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+"/shelly", nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", host, resp.StatusCode)
	}
	var info DeviceInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&info); err != nil {
		return nil, fmt.Errorf("%s: not a Shelly: %w", host, err)
	}
	if info.Gen < 2 || info.ID == "" || info.App == "" {
		return nil, fmt.Errorf("%s: not a Gen2+ Shelly", host)
	}
	return &info, nil
}

type rpcRequest struct {
	ID     int    `json:"id"`
	Method string `json:"method"`
	Params any    `json:"params,omitempty"`
}

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// Call runs one RPC method via POST http://host/rpc.
func (c *Client) Call(ctx context.Context, host, method string, params any) (json.RawMessage, error) {
	body, err := json.Marshal(rpcRequest{ID: 1, Method: method, Params: params})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+host+"/rpc", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out rpcResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return nil, fmt.Errorf("%s %s: HTTP %d, bad answer: %w", host, method, resp.StatusCode, err)
	}
	if out.Error != nil {
		return nil, &RPCError{Method: method, Code: out.Error.Code, Message: out.Error.Message}
	}
	return out.Result, nil
}

// RPCError is an error answer of the device (not a network error).
type RPCError struct {
	Method  string
	Code    int
	Message string
}

func (e *RPCError) Error() string {
	return fmt.Sprintf("%s: error %d: %s", e.Method, e.Code, e.Message)
}

// UploadChunk is the chunk size the Shelly web UI uses for OTA.Write.
const UploadChunk = 2048

// UploadStall is how long the device may accept no data before the upload
// fails. The device answers with an unchanged offset while it writes flash.
var UploadStall = 60 * time.Second

// Upload pushes a firmware ZIP to the device, like the "upload firmware"
// button of the Shelly web UI: OTA.Start, then OTA.Write chunks until the
// device reports the full size. The device then installs and reboots.
// progress is called with the number of bytes the device accepted.
func (c *Client) Upload(ctx context.Context, host string, data []byte, progress func(done, total int)) error {
	call := func(method string, params any) (json.RawMessage, error) {
		var lastErr error
		for try := 0; try < 3; try++ {
			cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			res, err := c.Call(cctx, host, method, params)
			cancel()
			var rpcErr *RPCError
			if err == nil || errors.As(err, &rpcErr) || ctx.Err() != nil {
				return res, err
			}
			lastErr = err // network error: try the same request again
			time.Sleep(time.Second)
		}
		return nil, lastErr
	}
	abort := func() {
		actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _ = c.Call(actx, host, "OTA.Abort", nil)
	}

	total := len(data)
	if _, err := call("OTA.Start", map[string]int{"size": total}); err != nil {
		return err
	}
	off := 0
	lastProgress := time.Now()
	wait := 50 * time.Millisecond
	for off < total {
		end := min(off+UploadChunk, total)
		res, err := call("OTA.Write", map[string]any{
			"offset": off,
			"data":   base64.StdEncoding.EncodeToString(data[off:end]),
		})
		if err != nil {
			abort()
			return fmt.Errorf("at byte %d of %d: %w", off, total, err)
		}
		var r struct {
			Offset int `json:"offset"`
		}
		if err := json.Unmarshal(res, &r); err != nil || r.Offset < off || r.Offset > total {
			abort()
			return fmt.Errorf("OTA.Write: unexpected answer at byte %d: %s", off, res)
		}
		if r.Offset == off {
			// Device is busy and took nothing: send the same chunk again, like the Shelly web UI.
			if time.Since(lastProgress) > UploadStall {
				abort()
				return fmt.Errorf("OTA.Write: device accepted no data for %s at byte %d", UploadStall, off)
			}
			select {
			case <-ctx.Done():
				abort()
				return ctx.Err()
			case <-time.After(wait):
			}
			wait = min(wait*2, time.Second)
			continue
		}
		// The device may accept only part of the chunk: go on from its offset.
		off, lastProgress, wait = r.Offset, time.Now(), 50*time.Millisecond
		if progress != nil {
			progress(min(off, total), total)
		}
	}
	return nil
}

// Update tells the device to download and install the firmware ZIP at url.
func (c *Client) Update(ctx context.Context, host, url string) error {
	_, err := c.Call(ctx, host, "Shelly.Update", map[string]string{"url": url})
	return err
}

// CompareVersions compares Shelly versions like "2.2.1" and "2.2.2-beta1".
// A pre-release is lower than the same version without a suffix.
// It returns -1, 0 or 1.
func CompareVersions(a, b string) int {
	an, ap := splitVersion(a)
	bn, bp := splitVersion(b)
	for i := 0; i < max(len(an), len(bn)); i++ {
		var x, y int
		if i < len(an) {
			x = an[i]
		}
		if i < len(bn) {
			y = bn[i]
		}
		if x != y {
			return cmp(x, y)
		}
	}
	switch {
	case ap == bp:
		return 0
	case ap == "":
		return 1
	case bp == "":
		return -1
	}
	aw, anum := splitPre(ap)
	bw, bnum := splitPre(bp)
	if aw != bw {
		return strings.Compare(aw, bw)
	}
	return cmp(anum, bnum)
}

func splitVersion(v string) ([]int, string) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	core, pre, _ := strings.Cut(v, "-")
	var nums []int
	for _, p := range strings.Split(core, ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			n = 0
		}
		nums = append(nums, n)
	}
	return nums, pre
}

// splitPre splits "beta12" into ("beta", 12).
func splitPre(p string) (string, int) {
	i := strings.IndexFunc(p, func(r rune) bool { return r >= '0' && r <= '9' })
	if i < 0 {
		return p, 0
	}
	n, _ := strconv.Atoi(p[i:])
	return p[:i], n
}

func cmp(x, y int) int {
	switch {
	case x < y:
		return -1
	case x > y:
		return 1
	}
	return 0
}
