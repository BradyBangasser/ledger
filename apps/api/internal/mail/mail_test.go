package mail

import (
	"bufio"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/mail"
	"strings"
	"testing"
	"time"
)

// fakeSMTP accepts one message on a local port (no TLS) and returns what it received.
func fakeSMTP(t *testing.T, advertiseAuth bool) (port int, got <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	ch := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		write := func(s string) { conn.Write([]byte(s + "\r\n")) }
		write("220 fake ESMTP")
		var data strings.Builder
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			cmd := strings.ToUpper(strings.TrimSpace(line))
			switch {
			case strings.HasPrefix(cmd, "EHLO"):
				if advertiseAuth {
					write("250-fake\r\n250 AUTH PLAIN")
				} else {
					write("250 fake")
				}
			case strings.HasPrefix(cmd, "MAIL"), strings.HasPrefix(cmd, "RCPT"):
				data.WriteString(strings.TrimSpace(line) + "\n")
				write("250 ok")
			case cmd == "DATA":
				write("354 go ahead")
				for {
					l, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if l == ".\r\n" {
						break
					}
					data.WriteString(l)
				}
				write("250 queued")
			case cmd == "QUIT":
				write("221 bye")
				ch <- data.String()
				return
			default:
				write("250 ok")
			}
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port, ch
}

func TestSendAndBuild(t *testing.T) {
	port, got := fakeSMTP(t, false)
	s := SMTP{Host: "127.0.0.1", Port: port}
	m := Message{FromName: "Brady Bangasser", From: "invoices@bangasser.dev", ReplyTo: "brady@bangasser.dev",
		To: "sam@example.com", Subject: "Invoice INV-AAAA-BBBB-CCCC — due soon", Text: "Hello Sam ✓", HTML: "<p>Hello Sam ✓</p>"}
	if err := s.Send(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	var raw string
	select {
	case raw = <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("no message received")
	}
	if !strings.Contains(raw, "MAIL FROM:<invoices@bangasser.dev>") || !strings.Contains(raw, "RCPT TO:<sam@example.com>") {
		t.Fatalf("envelope: %s", raw)
	}
	msg, err := mail.ReadMessage(strings.NewReader(raw[strings.Index(raw, "From:"):]))
	if err != nil {
		t.Fatal(err)
	}
	subject, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if subject != m.Subject || !strings.Contains(msg.Header.Get("From"), "Brady Bangasser") || msg.Header.Get("Reply-To") == "" ||
		!strings.HasSuffix(msg.Header.Get("Message-Id"), "@bangasser.dev>") {
		t.Fatalf("headers: %v (subject %q)", msg.Header, subject)
	}
	_, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	mr := multipart.NewReader(msg.Body, params["boundary"])
	var parts []string
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(p) // multipart decodes quoted-printable
		parts = append(parts, p.Header.Get("Content-Type")+"|"+string(b))
	}
	if len(parts) != 2 || parts[0] != "text/plain; charset=utf-8|Hello Sam ✓" || parts[1] != "text/html; charset=utf-8|<p>Hello Sam ✓</p>" {
		t.Fatalf("parts: %q", parts)
	}
}

func TestRefusesPlaintextPassword(t *testing.T) {
	port, _ := fakeSMTP(t, true)
	s := SMTP{Host: "127.0.0.1", Port: port, Username: "u", Password: "p"}
	err := s.Send(t.Context(), Message{From: "a@b.dev", To: "c@d.dev", Subject: "x", Text: "x"})
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("expected refusal, got %v", err)
	}
}

func TestHeaderInjection(t *testing.T) {
	if _, err := Build(Message{From: "a@b.dev", To: "c@d.dev", Subject: "hi\r\nBcc: evil@x.dev"}, time.Now()); err == nil {
		t.Fatal("line breaks in headers must be rejected")
	}
}
