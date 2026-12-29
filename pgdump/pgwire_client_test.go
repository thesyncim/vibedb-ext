package pgdump

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
)

func TestParsePGDSN(t *testing.T) {
	t.Run("url", func(t *testing.T) {
		got, err := parsePGDSN("postgres://alice:secret@db.local:5433/app")
		if err != nil {
			t.Fatalf("parsePGDSN: %v", err)
		}
		if got.addr != "db.local:5433" || got.user != "alice" || got.password != "secret" || got.database != "app" {
			t.Fatalf("unexpected DSN: %+v", got)
		}
	})
	t.Run("kv", func(t *testing.T) {
		got, err := parsePGDSN("host=127.0.0.1 port=6432 user=bob dbname=work")
		if err != nil {
			t.Fatalf("parsePGDSN: %v", err)
		}
		if got.addr != "127.0.0.1:6432" || got.user != "bob" || got.database != "work" {
			t.Fatalf("unexpected DSN: %+v", got)
		}
	})
	t.Run("empty", func(t *testing.T) {
		if _, err := parsePGDSN("   "); err == nil {
			t.Fatal("expected error for empty DSN")
		}
	})
}

func TestParsePGError(t *testing.T) {
	body := []byte("SERROR\x00C23505\x00Mduplicate key\x00Dkey already exists\x00\x00")
	err := parsePGError(body)
	if err.Severity != "ERROR" || err.Code != "23505" || err.Message != "duplicate key" || err.Detail != "key already exists" {
		t.Fatalf("unexpected PGError: %+v", err)
	}
	want := "postgres 23505: duplicate key (key already exists)"
	if err.Error() != want {
		t.Fatalf("Error() = %q, want %q", err.Error(), want)
	}
}

func writeTestFrame(t *testing.T, w io.Writer, typ byte, payload []byte) {
	t.Helper()
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)+4))
	if _, err := w.Write(hdr[:]); err != nil {
		t.Fatalf("write frame header: %v", err)
	}
	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			t.Fatalf("write frame payload: %v", err)
		}
	}
}

func readTestFrame(t *testing.T, r io.Reader) (byte, []byte) {
	t.Helper()
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		t.Fatalf("read frame header: %v", err)
	}
	n := int(binary.BigEndian.Uint32(hdr[1:])) - 4
	payload := make([]byte, n)
	if n > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			t.Fatalf("read frame payload: %v", err)
		}
	}
	return hdr[0], payload
}

func TestPingLocalAndImportPGWireConn(t *testing.T) {
	t.Run("ping", func(t *testing.T) {
		client, server := net.Pipe()
		defer client.Close()
		defer server.Close()

		done := make(chan struct{})
		go func() {
			defer close(done)
			var startupLen [4]byte
			if _, err := io.ReadFull(server, startupLen[:]); err != nil {
				t.Errorf("read startup len: %v", err)
				return
			}
			body := make([]byte, int(binary.BigEndian.Uint32(startupLen[:]))-4)
			if _, err := io.ReadFull(server, body); err != nil {
				t.Errorf("read startup body: %v", err)
				return
			}
			writeTestFrame(t, server, 'R', make([]byte, 4)) // AuthenticationOk
			writeTestFrame(t, server, 'Z', []byte{'I'})
			typ, payload := readTestFrame(t, server)
			if typ != 'Q' || string(payload) != "SELECT 1\x00" {
				t.Errorf("expected Query SELECT 1, got %q (%q)", typ, payload)
				return
			}
			writeTestFrame(t, server, 'C', []byte("SELECT 1\x00"))
			writeTestFrame(t, server, 'Z', []byte{'I'})
			typ, _ = readTestFrame(t, server)
			if typ != 'X' {
				t.Errorf("expected Terminate ('X'), got %q", typ)
			}
		}()

		if err := PingLocal(client, "postgres", "postgres"); err != nil {
			t.Fatalf("PingLocal: %v", err)
		}
		<-done
	})

	t.Run("unsupported_options", func(t *testing.T) {
		client, server := net.Pipe()
		defer client.Close()
		defer server.Close()

		if _, err := ImportPGWireConn(context.Background(), client, "postgres", "postgres", "", strings.NewReader(""), WithBulk(true)); !errors.Is(err, ErrBulkUnsupported) {
			t.Fatalf("WithBulk err = %v, want ErrBulkUnsupported", err)
		}
		if _, err := ImportPGWireConn(context.Background(), client, "postgres", "postgres", "", strings.NewReader(""), WithContinueOnError(true)); !errors.Is(err, ErrContinueOnErrorUnsupported) {
			t.Fatalf("WithContinueOnError err = %v, want ErrContinueOnErrorUnsupported", err)
		}
	})

	t.Run("sql_and_copy", func(t *testing.T) {
		client, server := net.Pipe()
		defer client.Close()
		defer server.Close()

		dump := "CREATE TABLE items (id int);\nCOPY public.items (id) FROM stdin;\n1\n2\n\\.\n"
		var gotCopyData string
		done := make(chan struct{})
		go func() {
			defer close(done)
			var startupLen [4]byte
			_, _ = io.ReadFull(server, startupLen[:])
			body := make([]byte, int(binary.BigEndian.Uint32(startupLen[:]))-4)
			_, _ = io.ReadFull(server, body)
			writeTestFrame(t, server, 'R', make([]byte, 4))
			writeTestFrame(t, server, 'Z', []byte{'I'})

			// 0. SET vibedb.copy_chunk_rows = 64
			typ, payload := readTestFrame(t, server)
			if typ != 'Q' || !strings.HasPrefix(string(payload), "SET vibedb.copy_chunk_rows = ") {
				t.Errorf("expected SET vibedb.copy_chunk_rows, got %q (%q)", typ, payload)
				return
			}
			writeTestFrame(t, server, 'C', []byte("SET\x00"))
			writeTestFrame(t, server, 'Z', []byte{'I'})

			// 1. CREATE TABLE query
			typ, _ = readTestFrame(t, server)
			if typ != 'Q' {
				t.Errorf("expected Query ('Q'), got %q", typ)
				return
			}
			writeTestFrame(t, server, 'C', []byte("CREATE TABLE\x00"))
			writeTestFrame(t, server, 'Z', []byte{'I'})

			// 2. COPY FROM stdin query
			typ, _ = readTestFrame(t, server)
			if typ != 'Q' {
				t.Errorf("expected Query ('Q'), got %q", typ)
				return
			}
			writeTestFrame(t, server, 'G', []byte{0, 0, 1, 0, 0})
			var b strings.Builder
			for {
				typ, payload := readTestFrame(t, server)
				if typ == 'd' {
					b.Write(payload)
					continue
				}
				if typ != 'c' {
					t.Errorf("expected CopyDone ('c'), got %q", typ)
					return
				}
				break
			}
			gotCopyData = b.String()
			writeTestFrame(t, server, 'C', []byte("COPY 2\x00"))
			writeTestFrame(t, server, 'Z', []byte{'I'})

			// 3. Terminate
			_, _ = readTestFrame(t, server)
		}()

		stats, err := ImportPGWireConn(context.Background(), client, "postgres", "postgres", "", strings.NewReader(dump))
		if err != nil {
			t.Fatalf("ImportPGWireConn: %v", err)
		}
		<-done
		if stats.Statements != 2 || stats.CopyTables != 1 || stats.RowsImported != 2 {
			t.Fatalf("unexpected stats: %+v", stats)
		}
		if gotCopyData != "1\n2\n" {
			t.Fatalf("copy data = %q, want %q", gotCopyData, "1\n2\n")
		}
	})
}
