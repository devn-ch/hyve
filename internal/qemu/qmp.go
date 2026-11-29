package qemu

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"time"
)

type QMPClient struct {
	conn   net.Conn
	reader *bufio.Reader
}

type qmpGreeting struct {
	QMPVersion struct {
		Major int `json:"major"`
		Minor int `json:"minor"`
		Micro int `json:"micro"`
	} `json:"QMP"`
}

type qmpCommand struct {
	Execute string `json:"execute"`
}

func ConnectQMP(socketPath string) (*QMPClient, error) {
	conn, err := net.DialTimeout(
		"unix",
		socketPath,
		2*time.Second,
	)
	if err != nil {
		return nil, fmt.Errorf("connect QMP: %w", err)
	}

	client := &QMPClient{
		conn:   conn,
		reader: bufio.NewReader(conn),
	}

	// Do not hang forever if QEMU does not answer the handshake,
	// e.g. because another client currently holds the monitor.
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))

	if err := client.readGreeting(); err != nil {
		conn.Close()
		return nil, err
	}

	if err := client.execute("qmp_capabilities"); err != nil {
		conn.Close()
		return nil, err
	}

	_ = conn.SetDeadline(time.Time{})

	return client, nil
}

func (c *QMPClient) readGreeting() error {
	line, err := c.reader.ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("read QMP greeting: %w", err)
	}

	var greeting qmpGreeting

	if err := json.Unmarshal(line, &greeting); err != nil {
		return fmt.Errorf("decode QMP greeting: %w", err)
	}

	return nil
}

func (c *QMPClient) execute(command string) error {
	request := qmpCommand{
		Execute: command,
	}

	data, err := json.Marshal(request)
	if err != nil {
		return err
	}

	data = append(data, '\n')

	if _, err := c.conn.Write(data); err != nil {
		return fmt.Errorf("send QMP command: %w", err)
	}

	_, err = c.readResponse(command)
	return err
}

type qmpResponse struct {
	Event  string          `json:"event,omitempty"`
	Return json.RawMessage `json:"return,omitempty"`
	Error  *struct {
		Class string `json:"class"`
		Desc  string `json:"desc"`
	} `json:"error,omitempty"`
}

// readResponse reads the next command response, skipping async events.
func (c *QMPClient) readResponse(command string) (json.RawMessage, error) {
	for {
		line, err := c.reader.ReadBytes('\n')
		if err != nil {
			return nil, fmt.Errorf("read QMP response: %w", err)
		}

		var response qmpResponse

		if err := json.Unmarshal(line, &response); err != nil {
			return nil, fmt.Errorf("decode QMP response: %w", err)
		}

		if response.Event != "" {
			continue
		}

		if response.Error != nil {
			return nil, fmt.Errorf(
				"QMP command %q failed: %s: %s",
				command,
				response.Error.Class,
				response.Error.Desc,
			)
		}

		return response.Return, nil
	}
}

// executeWithArgs runs a QMP command with arguments and returns its result.
func (c *QMPClient) executeWithArgs(
	command string,
	arguments map[string]interface{},
) (json.RawMessage, error) {
	data, err := json.Marshal(struct {
		Execute   string                 `json:"execute"`
		Arguments map[string]interface{} `json:"arguments,omitempty"`
	}{
		Execute:   command,
		Arguments: arguments,
	})
	if err != nil {
		return nil, err
	}

	data = append(data, '\n')

	if _, err := c.conn.Write(data); err != nil {
		return nil, fmt.Errorf("send QMP command: %w", err)
	}

	return c.readResponse(command)
}

// BalloonDevicePath is the QOM path of the balloon device added by Start.
const BalloonDevicePath = "/machine/peripheral/balloon0"

// balloonPollingInterval is how often (in seconds) the guest reports
// memory statistics through the balloon driver.
const balloonPollingInterval = 2

// GuestMemoryStats contains guest memory statistics reported by the
// virtio-balloon driver. Values are in bytes.
type GuestMemoryStats struct {
	Total     uint64
	Available uint64
	Free      uint64
}

// ErrGuestMemoryStatsUnavailable is returned while the guest has not yet
// reported memory statistics (e.g. no balloon driver in the guest).
var ErrGuestMemoryStatsUnavailable = fmt.Errorf("guest memory statistics not available")

// GuestMemoryStats reads the balloon statistics of the guest and enables
// statistics polling if it is not active yet.
func (c *QMPClient) GuestMemoryStats() (GuestMemoryStats, error) {
	data, err := c.executeWithArgs("qom-get", map[string]interface{}{
		"path":     BalloonDevicePath,
		"property": "guest-stats",
	})
	if err != nil {
		return GuestMemoryStats{}, err
	}

	var result struct {
		Stats      map[string]int64 `json:"stats"`
		LastUpdate int64            `json:"last-update"`
	}

	if err := json.Unmarshal(data, &result); err != nil {
		return GuestMemoryStats{}, fmt.Errorf("decode guest-stats: %w", err)
	}

	if result.LastUpdate == 0 {
		// Polling is disabled by default; enable it for the next call.
		_, err := c.executeWithArgs("qom-set", map[string]interface{}{
			"path":     BalloonDevicePath,
			"property": "guest-stats-polling-interval",
			"value":    balloonPollingInterval,
		})
		if err != nil {
			return GuestMemoryStats{}, err
		}

		return GuestMemoryStats{}, ErrGuestMemoryStatsUnavailable
	}

	value := func(key string) uint64 {
		if v, ok := result.Stats[key]; ok && v > 0 {
			return uint64(v)
		}

		return 0
	}

	stats := GuestMemoryStats{
		Total:     value("stat-total-memory"),
		Available: value("stat-available-memory"),
		Free:      value("stat-free-memory"),
	}

	if stats.Total == 0 {
		return GuestMemoryStats{}, ErrGuestMemoryStatsUnavailable
	}

	// Older guest kernels do not report available memory.
	if stats.Available == 0 {
		stats.Available = stats.Free
	}

	return stats, nil
}

// SetDeadline sets the read and write deadline of the QMP connection.
func (c *QMPClient) SetDeadline(t time.Time) error {
	return c.conn.SetDeadline(t)
}

// qmpCommandTimeout bounds how long a single lifecycle command may wait
// for its response, so a wedged monitor cannot block the caller forever.
const qmpCommandTimeout = 5 * time.Second

// SystemPowerdown asks the guest to shut down via an ACPI power button
// event. The guest may ignore it (e.g. no acpid running).
func (c *QMPClient) SystemPowerdown() error {
	_ = c.conn.SetDeadline(time.Now().Add(qmpCommandTimeout))
	defer c.conn.SetDeadline(time.Time{})

	return c.execute("system_powerdown")
}

// Eject removes the medium from the given removable block device. The
// eject is forced, because guest installers usually lock the CD-ROM tray.
func (c *QMPClient) Eject(device string) error {
	_, err := c.executeWithArgs("eject", map[string]interface{}{
		"device": device,
		"force":  true,
	})

	return err
}

// Quit terminates QEMU immediately, without involving the guest.
func (c *QMPClient) Quit() error {
	_ = c.conn.SetDeadline(time.Now().Add(qmpCommandTimeout))
	defer c.conn.SetDeadline(time.Time{})

	return c.execute("quit")
}

func (c *QMPClient) Close() error {
	if c.conn == nil {
		return nil
	}

	return c.conn.Close()
}
