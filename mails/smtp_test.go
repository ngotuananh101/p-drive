package mails

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"slices"
	"strings"
	"testing"
	"time"

	"go.laravel.com/mail"
)

func TestSMTPFailureOmitsServerReplyText(t *testing.T) {
	err := smtpFailure("auth", &textproto.Error{Code: 535, Msg: "private server reply"})
	if got := err.Error(); got != "SMTP auth: rejected (code 535)" {
		t.Fatalf("unexpected diagnostic: %q", got)
	}
}

func TestSMTPDeliversMIMEOverTLS(t *testing.T) {
	certServer := httptest.NewTLSServer(http.NotFoundHandler())
	serverTLS := &tls.Config{Certificates: certServer.TLS.Certificates}
	roots := x509.NewCertPool()
	roots.AddCert(certServer.Certificate())
	certServer.Close()
	for _, mode := range []string{"starttls", "tls"} {
		t.Run(mode, func(t *testing.T) {
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			result := make(chan error, 1)
			go func() {
				conn, err := listener.Accept()
				if err != nil {
					result <- err
					return
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
				result <- receiveTestMail(conn, serverTLS, mode)
			}()
			transport, err := newSMTPTransport("127.0.0.1", listener.Addr().(*net.TCPAddr).Port, mode, "test-user", "fake-password")
			if err != nil {
				t.Fatal(err)
			}
			transport.tlsConfig.RootCAs = roots
			err = transport.Send(t.Context(), &mail.Email{From: mail.Addr("from@example.test"), To: []mail.Address{mail.Addr("to@example.test")}, CC: []mail.Address{mail.Addr("cc@example.test")}, BCC: []mail.Address{mail.Addr("hidden@example.test")}, Subject: "Test subject", Text: "Test message"})
			if err != nil {
				t.Fatal(err)
			}
			if err := <-result; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSMTPRefusesToSendWithoutSTARTTLS(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	commands := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
		reader := bufio.NewReader(conn)
		fmt.Fprint(conn, "220 test ESMTP\r\n")
		if _, err = reader.ReadString('\n'); err != nil {
			return
		}
		fmt.Fprint(conn, "250-test\r\n250 AUTH PLAIN\r\n")
		line, _ := reader.ReadString('\n')
		commands <- line
	}()
	transport, err := newSMTPTransport("127.0.0.1", listener.Addr().(*net.TCPAddr).Port, "starttls", "test-user", "fake-password")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	err = transport.Send(ctx, &mail.Email{From: mail.Addr("from@example.test"), To: []mail.Address{mail.Addr("to@example.test")}, Subject: "Test", Text: "Test"})
	if err == nil || !strings.Contains(err.Error(), "did not offer STARTTLS") {
		t.Fatalf("expected missing STARTTLS error, got %v", err)
	}
	select {
	case line := <-commands:
		if line != "" {
			t.Fatalf("unexpected plaintext command: %q", line)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func receiveTestMail(conn net.Conn, cfg *tls.Config, mode string) error {
	if mode == "tls" {
		conn = tls.Server(conn, cfg)
	}
	p := textproto.NewConn(conn)
	if err := p.PrintfLine("220 test ESMTP"); err != nil {
		return err
	}
	secure := mode == "tls"
	var recipients []string
	for {
		line, err := p.ReadLine()
		if err != nil {
			return err
		}
		switch {
		case strings.HasPrefix(line, "EHLO "):
			if secure {
				err = p.PrintfLine("250-test\r\n250 AUTH PLAIN")
			} else {
				err = p.PrintfLine("250-test\r\n250 STARTTLS")
			}
		case line == "STARTTLS" && !secure:
			if err = p.PrintfLine("220 start TLS"); err != nil {
				return err
			}
			conn = tls.Server(conn, cfg)
			p = textproto.NewConn(conn)
			secure = true
		case strings.HasPrefix(line, "AUTH PLAIN ") && secure:
			if line != "AUTH PLAIN "+base64.StdEncoding.EncodeToString([]byte("\x00test-user\x00fake-password")) {
				return fmt.Errorf("unexpected test credentials")
			}
			err = p.PrintfLine("235 authenticated")
		case line == "MAIL FROM:<from@example.test>" && secure:
			err = p.PrintfLine("250 OK")
		case strings.HasPrefix(line, "RCPT TO:") && secure:
			recipients = append(recipients, line)
			err = p.PrintfLine("250 OK")
		case line == "DATA" && secure:
			if err = p.PrintfLine("354 send data"); err != nil {
				return err
			}
			message, err := p.ReadDotBytes()
			if err != nil {
				return err
			}
			if !strings.Contains(string(message), "Test message") || strings.Contains(string(message), "hidden@example.test") {
				return fmt.Errorf("unexpected MIME content")
			}
			if !slices.Equal(recipients, []string{"RCPT TO:<to@example.test>", "RCPT TO:<cc@example.test>", "RCPT TO:<hidden@example.test>"}) {
				return fmt.Errorf("unexpected envelope recipients: %v", recipients)
			}
			if err = p.PrintfLine("250 accepted"); err != nil {
				return err
			}
		case line == "QUIT":
			return p.PrintfLine("221 bye")
		default:
			return fmt.Errorf("unexpected SMTP command %q", line)
		}
		if err != nil {
			return err
		}
	}
}
