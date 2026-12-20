// Minecraft maintenance server.
//
// Shows a custom MOTD in the server list and disconnects anyone who tries to
// join with a maintenance message. Works with Java Edition 1.7 through
// current versions (plus the legacy pre-1.7 ping).
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
)

type config struct {
	addr        string
	motd1       string
	motd2       string
	kick        string
	versionText string
	icon        string // data URI, may be empty
	maxConns    int
	timeout     time.Duration
}

const (
	maxPacketSize = 1 << 16
	maxStringLen  = 32767
)

func main() {
	var iconPath string
	cfg := config{}
	flag.StringVar(&cfg.addr, "addr", ":25565", "listen address")
	flag.StringVar(&cfg.motd1, "motd1", "§c§lServer under maintenance", "first MOTD line")
	flag.StringVar(&cfg.motd2, "motd2", "§7We'll be back soon!", "second MOTD line")
	flag.StringVar(&cfg.kick, "kick", "§cThe server is currently under maintenance.\n§7Please try again later.", "disconnect message shown on join")
	flag.StringVar(&cfg.versionText, "version", "§cMaintenance", "text shown in place of the version/ping")
	flag.StringVar(&iconPath, "icon", "", "optional 64x64 PNG server icon")
	flag.IntVar(&cfg.maxConns, "max-conns", 512, "max concurrent connections")
	flag.DurationVar(&cfg.timeout, "timeout", 10*time.Second, "per-connection I/O timeout")
	flag.Parse()

	if iconPath != "" {
		data, err := os.ReadFile(iconPath)
		if err != nil {
			log.Fatalf("reading icon: %v", err)
		}
		cfg.icon = "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)
	}

	ln, err := net.Listen("tcp", cfg.addr)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	log.Printf("maintenance server listening on %s", ln.Addr())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		log.Println("shutting down...")
		ln.Close()
	}()

	var wg sync.WaitGroup
	sem := make(chan struct{}, cfg.maxConns)
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			log.Printf("accept: %v", err)
			continue
		}
		select {
		case sem <- struct{}{}:
		default:
			conn.Close() // too many connections
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			defer conn.Close()
			if err := handle(conn, &cfg); err != nil && !isBenign(err) {
				log.Printf("%s: %v", conn.RemoteAddr(), err)
			}
		}()
	}
	wg.Wait()
}

func isBenign(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func handle(conn net.Conn, cfg *config) error {
	br := bufio.NewReader(conn)
	deadline := func() { conn.SetDeadline(time.Now().Add(cfg.timeout)) }
	deadline()

	// Legacy (pre-1.7) ping starts with 0xFE.
	if b, err := br.Peek(1); err == nil && b[0] == 0xFE {
		return handleLegacy(conn, br, cfg)
	}

	// Handshake
	id, r, err := readPacket(br)
	if err != nil {
		return err
	}
	if id != 0x00 {
		return fmt.Errorf("expected handshake, got packet 0x%02x", id)
	}
	proto, err := readVarInt(r)
	if err != nil {
		return err
	}
	host, err := readString(r)
	if err != nil {
		return err
	}
	var port uint16
	if err := binary.Read(r, binary.BigEndian, &port); err != nil {
		return err
	}
	next, err := readVarInt(r)
	if err != nil {
		return err
	}

	switch next {
	case 1:
		return handleStatus(conn, br, cfg, deadline)
	case 2, 3: // login / transfer
		return handleLogin(conn, br, cfg, host, port, proto)
	default:
		return fmt.Errorf("unknown next state %d", next)
	}
}

func handleStatus(conn net.Conn, br *bufio.Reader, cfg *config, deadline func()) error {
	status := map[string]any{
		"version":     map[string]any{"name": cfg.versionText, "protocol": -1},
		"players":     map[string]any{"max": 0, "online": 0},
		"description": map[string]any{"text": cfg.motd1 + "\n" + cfg.motd2},
	}
	if cfg.icon != "" {
		status["favicon"] = cfg.icon
	}
	body, _ := json.Marshal(status)

	for i := 0; i < 4; i++ { // status request + ping, with a little slack
		deadline()
		id, r, err := readPacket(br)
		if err != nil {
			return err
		}
		switch id {
		case 0x00: // status request
			var buf bytes.Buffer
			writeString(&buf, string(body))
			if err := writePacket(conn, 0x00, buf.Bytes()); err != nil {
				return err
			}
		case 0x01: // ping -> echo payload
			payload := make([]byte, 8)
			if _, err := io.ReadFull(r, payload); err != nil {
				return err
			}
			return writePacket(conn, 0x01, payload)
		default:
			return fmt.Errorf("unexpected status packet 0x%02x", id)
		}
	}
	return nil
}

func handleLogin(conn net.Conn, br *bufio.Reader, cfg *config, host string, port uint16, proto int32) error {
	id, r, err := readPacket(br)
	if err != nil {
		return err
	}
	if id != 0x00 {
		return fmt.Errorf("expected login start, got 0x%02x", id)
	}
	name, err := readString(r)
	if err != nil {
		return err
	}
	log.Printf("login attempt: %q from %s (proto %d, via %s:%d)", name, conn.RemoteAddr(), proto, host, port)

	msg, _ := json.Marshal(map[string]string{"text": cfg.kick})
	var buf bytes.Buffer
	writeString(&buf, string(msg))
	return writePacket(conn, 0x00, buf.Bytes()) // login-state Disconnect
}

// Legacy server list ping (Beta 1.8 – 1.6).
func handleLegacy(conn net.Conn, br *bufio.Reader, cfg *config) error {
	br.ReadByte() // 0xFE
	modern := false
	if b, err := br.Peek(1); err == nil && b[0] == 0x01 {
		modern = true
	}
	strip := func(s string) string { return strings.ReplaceAll(s, "\n", " ") }

	var s string
	if modern {
		// §1 \0 protocol \0 version \0 motd \0 online \0 max
		s = strings.Join([]string{"§1", "127", cfg.versionText, strip(cfg.motd1 + " " + cfg.motd2), "0", "0"}, "\x00")
	} else {
		s = strip(cfg.motd1+" "+cfg.motd2) + "§0§0"
	}
	u := utf16.Encode([]rune(s))
	out := make([]byte, 3+2*len(u))
	out[0] = 0xFF
	binary.BigEndian.PutUint16(out[1:], uint16(len(u)))
	for i, c := range u {
		binary.BigEndian.PutUint16(out[3+2*i:], c)
	}
	_, err := conn.Write(out)
	return err
}

// ---- protocol helpers ----

func readVarInt(r io.ByteReader) (int32, error) {
	var result uint32
	for i := 0; i < 5; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return 0, err
		}
		result |= uint32(b&0x7F) << (7 * i)
		if b&0x80 == 0 {
			return int32(result), nil
		}
	}
	return 0, errors.New("varint too long")
}

func appendVarInt(b []byte, v int32) []byte {
	u := uint32(v)
	for u >= 0x80 {
		b = append(b, byte(u)|0x80)
		u >>= 7
	}
	return append(b, byte(u))
}

func readString(r *bytes.Reader) (string, error) {
	n, err := readVarInt(r)
	if err != nil {
		return "", err
	}
	if n < 0 || n > maxStringLen*4 || int(n) > r.Len() {
		return "", errors.New("invalid string length")
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", err
	}
	return string(buf), nil
}

func writeString(w *bytes.Buffer, s string) {
	w.Write(appendVarInt(nil, int32(len(s))))
	w.WriteString(s)
}

// readPacket reads one uncompressed packet and returns its ID and a reader over the body.
func readPacket(br *bufio.Reader) (int32, *bytes.Reader, error) {
	length, err := readVarInt(br)
	if err != nil {
		return 0, nil, err
	}
	if length < 1 || length > maxPacketSize {
		return 0, nil, fmt.Errorf("bad packet length %d", length)
	}
	data := make([]byte, length)
	if _, err := io.ReadFull(br, data); err != nil {
		return 0, nil, err
	}
	r := bytes.NewReader(data)
	id, err := readVarInt(r)
	if err != nil {
		return 0, nil, err
	}
	return id, r, nil
}

func writePacket(w io.Writer, id int32, body []byte) error {
	payload := appendVarInt(nil, id)
	payload = append(payload, body...)
	out := appendVarInt(nil, int32(len(payload)))
	out = append(out, payload...)
	_, err := w.Write(out)
	return err
}
