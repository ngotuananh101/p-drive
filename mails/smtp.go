package mails

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/smtp"
	"net/textproto"
	"slices"
	"strconv"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/config"
	"go.laravel.com/mail"
)

const smtpTimeout = 15 * time.Second

type smtpTransport struct {
	host       string
	port       int
	encryption string
	username   string
	password   string
	tlsConfig  *tls.Config
}

var _ mail.Transport = (*smtpTransport)(nil)

func RegisterSMTP(app *laravel.Registrar) error {
	if app.Config().Mail.Mailer != "smtp" {
		return nil
	}
	transport, err := smtpFromEnv(app.Env())
	if err != nil {
		return err
	}
	app.Mailer("smtp", transport)
	return nil
}

func smtpFromEnv(env *config.Env) (*smtpTransport, error) {
	encryption := strings.ToLower(strings.TrimSpace(env.String("MAIL_ENCRYPTION", "starttls")))
	port := 587
	if encryption == "tls" {
		port = 465
	}
	return newSMTPTransport(
		strings.TrimSpace(env.String("MAIL_HOST", "")), env.Int("MAIL_PORT", port), encryption,
		env.String("MAIL_USERNAME", ""), env.String("MAIL_PASSWORD", ""),
	)
}

func newSMTPTransport(host string, port int, encryption, username, password string) (*smtpTransport, error) {
	if host == "" || strings.ContainsAny(host, " /\\@[]\r\n\t") || (strings.Contains(host, ":") && net.ParseIP(host) == nil) {
		return nil, errors.New("MAIL_HOST must be an SMTP hostname or IP without a port")
	}
	if port < 1 || port > 65535 {
		return nil, errors.New("MAIL_PORT must be between 1 and 65535")
	}
	if encryption != "starttls" && encryption != "tls" {
		return nil, errors.New("MAIL_ENCRYPTION must be starttls or tls")
	}
	if (username == "") != (password == "") || strings.ContainsRune(username, 0) || strings.ContainsRune(password, 0) {
		return nil, errors.New("MAIL_USERNAME and MAIL_PASSWORD must both be set or both be empty")
	}
	return &smtpTransport{host: host, port: port, encryption: encryption, username: username, password: password,
		tlsConfig: &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}}, nil
}

// SMTPError reports only the failing step and a structured status, never the SMTP reply text.
type SMTPError struct {
	Stage  string
	Reason string
	Code   int
}

func (e *SMTPError) Error() string {
	if e.Code != 0 {
		return fmt.Sprintf("SMTP %s: %s (code %d)", e.Stage, e.Reason, e.Code)
	}
	return fmt.Sprintf("SMTP %s: %s", e.Stage, e.Reason)
}

func smtpFailure(stage string, err error) *SMTPError {
	failure := &SMTPError{Stage: stage, Reason: "failed"}
	var reply *textproto.Error
	var dns *net.DNSError
	var network net.Error
	var certificate *tls.CertificateVerificationError
	var hostname x509.HostnameError
	var authority x509.UnknownAuthorityError
	var record tls.RecordHeaderError
	switch {
	case errors.As(err, &hostname):
		failure.Reason = "certificate_hostname_mismatch"
	case errors.As(err, &authority):
		failure.Reason = "certificate_untrusted"
	case errors.As(err, &certificate):
		failure.Reason = "certificate_invalid"
	case errors.As(err, &record):
		failure.Reason = "invalid_tls_record"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		failure.Reason = "connection_closed"
	case errors.As(err, &reply):
		failure.Reason, failure.Code = "rejected", reply.Code
	case errors.Is(err, context.Canceled):
		failure.Reason = "canceled"
	case errors.As(err, &network) && network.Timeout():
		failure.Reason = "timeout"
	case errors.As(err, &dns):
		failure.Reason = "dns_failure"
	}
	return failure
}

// CheckSMTP verifies the connection, TLS, authentication and envelope sender without sending mail.
func CheckSMTP(ctx context.Context, cfg *config.Config) error {
	if cfg.Mail.Mailer != "smtp" {
		return errors.New("MAIL_MAILER must be smtp")
	}
	s, err := smtpFromEnv(config.ReadEnv(cfg.App.BasePath))
	if err != nil {
		return err
	}
	return s.withClient(ctx, func(client *smtp.Client) error {
		if err := client.Mail(cfg.Mail.FromAddress); err != nil {
			return smtpFailure("sender", err)
		}
		return nil
	})
}

func (s *smtpTransport) Send(ctx context.Context, email *mail.Email) error {
	raw, err := email.MIME(ctx)
	if err != nil {
		return smtpFailure("render", err)
	}
	return s.withClient(ctx, func(client *smtp.Client) error {
		if err := client.Mail(email.From.Email); err != nil {
			return smtpFailure("sender", err)
		}
		for _, recipients := range [][]mail.Address{email.To, email.CC, email.BCC} {
			for _, recipient := range recipients {
				if err := client.Rcpt(recipient.Email); err != nil {
					return smtpFailure("recipient", err)
				}
			}
		}
		data, err := client.Data()
		if err != nil {
			return smtpFailure("data", err)
		}
		if _, err := data.Write(raw); err != nil {
			return smtpFailure("write", err)
		}
		if err := data.Close(); err != nil {
			return smtpFailure("submit", err)
		}
		return nil
	})
}

func (s *smtpTransport) withClient(ctx context.Context, work func(*smtp.Client) error) error {
	ctx, cancel := context.WithTimeout(ctx, smtpTimeout)
	defer cancel()

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(s.host, strconv.Itoa(s.port)))
	if err != nil {
		return smtpFailure("connect", err)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return smtpFailure("deadline", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	var secureConn net.Conn = conn
	if s.encryption == "tls" {
		tlsConn := tls.Client(conn, s.tlsConfig)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return smtpFailure("tls", err)
		}
		secureConn = tlsConn
	}
	client, err := smtp.NewClient(secureConn, s.host)
	if err != nil {
		return smtpFailure("greeting", err)
	}
	defer client.Close()
	if err := client.Hello("localhost"); err != nil {
		return smtpFailure("hello", err)
	}
	if s.encryption == "starttls" {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return &SMTPError{Stage: "starttls", Reason: "did not offer STARTTLS"}
		}
		if err := client.StartTLS(s.tlsConfig); err != nil {
			return smtpFailure("starttls", err)
		}
	}
	if s.username != "" {
		ok, methods := client.Extension("AUTH")
		if !ok || !slices.Contains(strings.Fields(strings.ToUpper(methods)), "PLAIN") {
			return &SMTPError{Stage: "auth", Reason: "AUTH PLAIN not offered"}
		}
		if err := client.Auth(smtp.PlainAuth("", s.username, s.password, s.host)); err != nil {
			return smtpFailure("auth", err)
		}
	}
	if err := work(client); err != nil {
		return err
	}
	_ = client.Quit()
	return nil
}
