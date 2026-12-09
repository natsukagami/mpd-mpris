package mpris

import (
	"bufio"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/godbus/dbus/v5/prop"
	"github.com/natsukagami/mpd-mpris/mpd"
)

type fakeMPD struct {
	ln       net.Listener
	mu       sync.Mutex
	volume   int
	lastSetV int
}

func startFakeMPD(t *testing.T, initialVolume int) *fakeMPD {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	f := &fakeMPD{ln: ln, volume: initialVolume, lastSetV: -1}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(conn)
		}
	}()
	return f
}

func (f *fakeMPD) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_, _ = conn.Write([]byte("OK MPD 0.23.0\n"))
	sc := bufio.NewScanner(conn)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "status":
			f.mu.Lock()
			vol := f.volume
			f.mu.Unlock()
			_, _ = fmt.Fprintf(conn, "volume: %d\nrepeat: 0\nrandom: 0\nsingle: 0\nconsume: 0\nstate: stop\nOK\n", vol)
		case line == "currentsong":
			_, _ = conn.Write([]byte("OK\n"))
		case line == "config":
			_, _ = conn.Write([]byte("music_directory: /tmp\nOK\n"))
		case strings.HasPrefix(line, "setvol "):
			arg := strings.Trim(strings.TrimPrefix(line, "setvol "), "\"")
			v, err := strconv.Atoi(arg)
			if err != nil || v < 0 || v > 100 {
				_, _ = fmt.Fprintf(conn, "ACK [2@0] {setvol} invalid volume %q\n", arg)
				continue
			}
			f.mu.Lock()
			f.volume = v
			f.lastSetV = v
			f.mu.Unlock()
			_, _ = conn.Write([]byte("OK\n"))
		case strings.HasPrefix(line, "idle"):
			// Block until closed.
			for sc.Scan() {
				if strings.TrimSpace(sc.Text()) == "noidle" {
					_, _ = conn.Write([]byte("OK\n"))
					break
				}
			}
		case line == "close":
			return
		default:
			_, _ = conn.Write([]byte("OK\n"))
		}
	}
}

func TestStatusUpdatePropagatesSmallVolumeChanges(t *testing.T) {
	srv := startFakeMPD(t, 50)
	client, err := mpd.Dial("tcp", srv.ln.Addr().String())
	if err != nil {
		t.Fatalf("mpd.Dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	p := &Player{
		Instance: &Instance{mpd: client},
		status: Status{
			PlaybackStatus: PlaybackStatusStopped,
			LoopStatus:     LoopStatusNone,
			Volume:         0.50,
		},
	}

	// Change volume in MPD by 10% (50 -> 60). MPRIS volume is in [0, 1], so
	// delta is 0.10. With the buggy 0.5 threshold (50%), this update was dropped.
	srv.mu.Lock()
	srv.volume = 60
	srv.mu.Unlock()

	if derr := p.status.Update(p); derr != nil {
		t.Fatalf("Update: %v", derr)
	}
	if math.Abs(p.status.Volume-0.60) > 1e-9 {
		t.Fatalf("status.Volume = %v, want 0.60", p.status.Volume)
	}
}

func TestOnVolumeClampsAbove100AndBelow0(t *testing.T) {
	srv := startFakeMPD(t, 50)
	client, err := mpd.Dial("tcp", srv.ln.Addr().String())
	if err != nil {
		t.Fatalf("mpd.Dial: %v", err)
	}
	t.Cleanup(func() { _ = client.Close() })

	p := &Player{
		Instance: &Instance{mpd: client},
		status:   Status{Volume: 0.50},
	}

	// MPRIS clients may send volume > 1.0; MPD rejects setvol > 100.
	if derr := p.OnVolume(&prop.Change{Value: 1.5}); derr != nil {
		t.Fatalf("OnVolume(1.5) returned error: %v", derr)
	}
	srv.mu.Lock()
	gotHigh := srv.lastSetV
	srv.mu.Unlock()
	if gotHigh != 100 {
		t.Fatalf("MPD setvol = %d, want 100", gotHigh)
	}
	if math.Abs(p.status.Volume-1.0) > 1e-9 {
		t.Fatalf("status.Volume = %v, want 1.0", p.status.Volume)
	}

	if derr := p.OnVolume(&prop.Change{Value: -0.25}); derr != nil {
		t.Fatalf("OnVolume(-0.25) returned error: %v", derr)
	}
	srv.mu.Lock()
	gotLow := srv.lastSetV
	srv.mu.Unlock()
	if gotLow != 0 {
		t.Fatalf("MPD setvol = %d, want 0", gotLow)
	}
	if math.Abs(p.status.Volume-0.0) > 1e-9 {
		t.Fatalf("status.Volume = %v, want 0.0", p.status.Volume)
	}
}
