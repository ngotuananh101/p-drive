package mails

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	laravel "go.laravel.com"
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
	env := app.Env()
	encryption := strings.ToLower(strings.TrimSpace(env.String("MAIL_ENCRYPTION", "starttls")))
	port := 587
	if encryption == "tls" {
		port = 465
	}
	transport, err := newSMTPTransport(
		strings.TrimSpace(env.String("MAIL_HOST", "")), env.Int("MAIL_PORT", port), encryption,
		env.String("MAIL_USERNAME", ""), env.String("MAIL_PASSWORD", ""),
	)
	if err != nil {
		return err
	}
	app.Mailer("smtp", transport)
	return nil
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

func (s *smtpTransport) Send(ctx context.Context, email *mail.Email) error {
	ctx, cancel := context.WithTimeout(ctx, smtpTimeout)
	defer cancel()
	raw, err := email.MIME(ctx)
	if err != nil {
		return fmt.Errorf("render SMTP message: %w", err)
	}

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(s.host, strconv.Itoa(s.port)))
	if err != nil {
		return fmt.Errorf("connect to SMTP server: %w", err)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return fmt.Errorf("set SMTP deadline: %w", err)
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	var secureConn net.Conn = conn
	if s.encryption == "tls" {
		tlsConn := tls.Client(conn, s.tlsConfig)
		if err := tlsConn.HandshakeContext(ctx); err != nil {
			return fmt.Errorf("establish SMTP TLS: %w", err)
		}
		secureConn = tlsConn
	}
	client, err := smtp.NewClient(secureConn, s.host)
	if err != nil {
		return fmt.Errorf("read SMTP greeting: %w", err)
	}
	defer client.Close()
	if s.encryption == "starttls" {
		if ok, _ := client.Extension("STARTTLS"); !ok {
			return errors.New("SMTP server did not offer STARTTLS")
		}
		if err := client.StartTLS(s.tlsConfig); err != nil {
			return fmt.Errorf("establish SMTP STARTTLS: %w", err)
		}
	}
	if s.username != "" {
		if err := client.Auth(smtp.PlainAuth("", s.username, s.password, s.host)); err != nil {
			return errors.New("SMTP authentication failed (server must support AUTH PLAIN)")
		}
	}
	if err := client.Mail(email.From.Email); err != nil {
		return fmt.Errorf("set SMTP sender: %w", err)
	}
	for _, recipients := range [][]mail.Address{email.To, email.CC, email.BCC} {
		for _, recipient := range recipients {
			if err := client.Rcpt(recipient.Email); err != nil {
				return fmt.Errorf("set SMTP recipient: %w", err)
			}
		}
	}
	data, err := client.Data()
	if err != nil {
		return fmt.Errorf("open SMTP message: %w", err)
	}
	if _, err := data.Write(raw); err != nil {
		return fmt.Errorf("write SMTP message: %w", err)
	}
	if err := data.Close(); err != nil {
		return fmt.Errorf("submit SMTP message: %w", err)
	}
	_ = client.Quit()
	return nil
}
