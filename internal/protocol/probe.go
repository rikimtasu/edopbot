package protocol

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
)

// ProbeResult summarizes a non-destructive TCP connectivity check against an EDOPro or YGOPro server.
type ProbeResult struct {
	Reachable bool            `json:"reachable"`
	Protocol  ProtocolDialect `json:"protocol"`
	Address   string          `json:"address"`
	LatencyMS int64           `json:"latency_ms"`
	Detail    string          `json:"detail,omitempty"`
	Error     string          `json:"error,omitempty"`
}

// ProbeServer performs a fast TCP connectivity check against an EDOPro or YGOPro/srvpro server
// without joining or creating a room.
func ProbeServer(ctx context.Context, dialect ProtocolDialect, host string, port int, timeout time.Duration) ProbeResult {
	host = strings.TrimSpace(host)
	if host == "" {
		host = "127.0.0.1"
	}
	if port <= 0 {
		port = 7911
	}
	if dialect == "" {
		dialect = DialectEDOPro
	}
	if timeout <= 0 {
		timeout = 4 * time.Second
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	res := ProbeResult{
		Protocol: dialect,
		Address:  addr,
	}
	dialCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	start := time.Now()
	var dialer net.Dialer
	conn, err := dialer.DialContext(dialCtx, "tcp", addr)
	elapsed := time.Since(start)
	res.LatencyMS = elapsed.Milliseconds()
	if err != nil {
		res.Error = err.Error()
		res.Detail = fmt.Sprintf("TCP connect failed (%s)", addr)
		return res
	}
	_ = conn.Close()
	res.Reachable = true
	res.Detail = fmt.Sprintf("TCP reachable (%d ms) for %s at %s", res.LatencyMS, dialect, addr)
	return res
}
