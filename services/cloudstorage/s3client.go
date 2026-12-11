package cloudstorage

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type S3Settings struct {
	Bucket          string `json:"bucket"`
	Region          string `json:"region"`
	Endpoint        string `json:"endpoint"`
	AddressingStyle string `json:"addressing_style"`
	SkipTLSVerify   bool   `json:"skip_tls_verify"`
	DirectDownload  bool   `json:"direct_download"`
	DirectUpload    bool   `json:"direct_upload"`
	// MaxUploadBytes is legacy persisted data. It stays in the JSON shape so
	// existing plaintext and sealed settings keep matching, but no policy reads,
	// exposes, or enforces it.
	MaxUploadBytes int64 `json:"max_upload_bytes"`
}

type S3Credentials struct {
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
	SessionToken    string `json:"session_token"`
}

type S3Client struct {
	settings    S3Settings
	credentials S3Credentials
	host        string
	client      *http.Client
}

const s3RequestTimeout = 30 * time.Minute

var (
	s3DNSLabel        = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	s3AccessKey       = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	s3CredentialValue = regexp.MustCompile(`^[!-~]+$`)
)

// S3InputError identifies the rejected field without including its value.
type S3InputError string

func (e S3InputError) Error() string { return "s3: invalid " + string(e) }

func NewS3Client(settings S3Settings, credentials S3Credentials) (*S3Client, error) {
	settings.Bucket = strings.TrimSpace(settings.Bucket)
	if len(settings.Bucket) < 3 || len(settings.Bucket) > 63 || !s3DNSName(settings.Bucket) {
		return nil, S3InputError("bucket")
	}
	if _, err := netip.ParseAddr(settings.Bucket); err == nil {
		return nil, S3InputError("bucket")
	}
	settings.Region = strings.ToLower(strings.TrimSpace(settings.Region))
	if settings.Region == "" {
		settings.Region = "us-east-1"
	}
	if !s3DNSLabel.MatchString(settings.Region) {
		return nil, S3InputError("region")
	}

	settings.Endpoint = strings.TrimSpace(settings.Endpoint)
	if settings.Endpoint == "" {
		suffix := "amazonaws.com"
		if strings.HasPrefix(settings.Region, "cn-") {
			suffix = "amazonaws.com.cn"
		}
		settings.Endpoint = "https://s3." + settings.Region + "." + suffix
	}
	host, port, err := s3EndpointHost(settings.Endpoint)
	if err != nil {
		return nil, S3InputError("endpoint")
	}
	authority := s3Authority(host, port)
	settings.Endpoint = "https://" + authority
	settings.AddressingStyle = strings.ToLower(strings.TrimSpace(settings.AddressingStyle))
	if settings.AddressingStyle == "" {
		settings.AddressingStyle = "virtual"
		if strings.Contains(settings.Bucket, ".") {
			settings.AddressingStyle = "path"
		}
	}
	switch settings.AddressingStyle {
	case "virtual":
		if _, err := netip.ParseAddr(host); err == nil {
			return nil, S3InputError("addressing_style")
		}
		host = settings.Bucket + "." + host
		if !s3DNSName(host) {
			return nil, S3InputError("addressing_style")
		}
	case "path":
	default:
		return nil, S3InputError("addressing_style")
	}

	if !s3AccessKey.MatchString(credentials.AccessKeyID) {
		return nil, S3InputError("access_key_id")
	}
	if !s3CredentialValue.MatchString(credentials.SecretAccessKey) {
		return nil, S3InputError("secret_access_key")
	}
	if credentials.SessionToken != "" && !s3CredentialValue.MatchString(credentials.SessionToken) {
		return nil, S3InputError("session_token")
	}

	authority = s3Authority(host, port)
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		DialContext: s3PinnedDial(host, port, net.DefaultResolver, dialer.DialContext),
		// Explicit per-connection opt-out. TLS encryption and destination restrictions remain active.
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host, InsecureSkipVerify: settings.SkipTLSVerify},
		ForceAttemptHTTP2:     true,
		DisableCompression:    true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		IdleConnTimeout:       30 * time.Second,
		MaxIdleConnsPerHost:   2,
	}
	return &S3Client{
		settings:    settings,
		credentials: credentials,
		host:        authority,
		client: &http.Client{
			Transport:     transport,
			Timeout:       s3RequestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (c *S3Client) Settings() S3Settings {
	return c.settings
}

func (c *S3Client) Identity() string {
	return c.settings.Endpoint + "/" + c.settings.Bucket
}

func (c *S3Client) request(ctx context.Context, method, key string, query url.Values, headers http.Header, body []byte) (*http.Response, error) {
	path := "/" + key
	if c.settings.AddressingStyle == "path" {
		path = "/" + c.settings.Bucket + path
	}
	target := url.URL{Scheme: "https", Host: c.host, Path: path, RawPath: s3URIEncode(path, true), RawQuery: s3CanonicalQuery(query)}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("s3: invalid request")
	}
	for _, key := range slices.Sorted(maps.Keys(headers)) {
		name := http.CanonicalHeaderKey(key)
		switch name {
		case "Host", "Authorization", "X-Amz-Date", "X-Amz-Content-Sha256", "X-Amz-Security-Token", "Content-Length",
			"Connection", "Expect", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "User-Agent":
			continue
		}
		for _, value := range headers[key] {
			req.Header.Add(name, value)
		}
	}
	c.sign(req, body, time.Now().UTC())

	// net/http parses Location before calling CheckRedirect. Hide it while Do
	// runs so even an invalid redirect URL is returned as the original response.
	client := *c.client
	var redirectHeaders http.Header
	client.Transport = s3RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := c.client.Transport.RoundTrip(req)
		if err == nil && resp != nil && resp.StatusCode >= 300 && resp.StatusCode < 400 && resp.Header.Get("Location") != "" {
			redirectHeaders = resp.Header
			resp.Header = resp.Header.Clone()
			resp.Header.Del("Location")
		}
		return resp, err
	})
	resp, err := client.Do(req)
	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			return nil, context.Canceled
		case errors.Is(err, context.DeadlineExceeded):
			return nil, context.DeadlineExceeded
		default:
			return nil, errors.New("s3: HTTPS request failed")
		}
	}
	if redirectHeaders != nil {
		resp.Header = redirectHeaders
	}
	return resp, nil
}

type s3RoundTripFunc func(*http.Request) (*http.Response, error)

func (f s3RoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func (c *S3Client) sign(req *http.Request, body []byte, now time.Time) {
	payload := s3SHA256(body)
	date := now.Format("20060102")
	timestamp := now.Format("20060102T150405Z")
	req.Header.Set("X-Amz-Date", timestamp)
	req.Header.Set("X-Amz-Content-Sha256", payload)
	if c.credentials.SessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", c.credentials.SessionToken)
	}

	headerValues := make(map[string][]string, len(req.Header)+1)
	headerValues["host"] = []string{req.Host}
	for name, values := range req.Header {
		name = strings.ToLower(name)
		for _, value := range values {
			headerValues[name] = append(headerValues[name], strings.Join(strings.FieldsFunc(value, func(r rune) bool {
				return r == ' ' || r == '\t'
			}), " "))
		}
	}
	names := slices.Sorted(maps.Keys(headerValues))
	var canonicalHeaders strings.Builder
	for _, name := range names {
		canonicalHeaders.WriteString(name + ":" + strings.Join(headerValues[name], ",") + "\n")
	}
	signedHeaders := strings.Join(names, ";")
	canonicalRequest := strings.Join([]string{
		req.Method, req.URL.EscapedPath(), req.URL.RawQuery, canonicalHeaders.String(), signedHeaders, payload,
	}, "\n")
	scope := c.scope(timestamp)
	toSign := "AWS4-HMAC-SHA256\n" + timestamp + "\n" + scope + "\n" + s3SHA256([]byte(canonicalRequest))
	signature := hex.EncodeToString(s3HMAC(c.signingKey(date), toSign))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+c.credentials.AccessKeyID+"/"+scope+
		", SignedHeaders="+signedHeaders+", Signature="+signature)
}

func s3CanonicalQuery(query url.Values) string {
	type pair struct{ key, value string }
	var pairs []pair
	for key, values := range query {
		name := s3URIEncode(key, false)
		for _, value := range values {
			pairs = append(pairs, pair{name, s3URIEncode(value, false)})
		}
	}
	slices.SortFunc(pairs, func(a, b pair) int {
		if order := strings.Compare(a.key, b.key); order != 0 {
			return order
		}
		return strings.Compare(a.value, b.value)
	})
	var canonical strings.Builder
	for i, pair := range pairs {
		if i > 0 {
			canonical.WriteByte('&')
		}
		canonical.WriteString(pair.key + "=" + pair.value)
	}
	return canonical.String()
}

func s3URIEncode(value string, preserveSlash bool) string {
	const digits = "0123456789ABCDEF"
	var encoded strings.Builder
	for i := range len(value) {
		b := value[i]
		if b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' ||
			b == '-' || b == '_' || b == '.' || b == '~' || b == '/' && preserveSlash {
			encoded.WriteByte(b)
		} else {
			encoded.WriteByte('%')
			encoded.WriteByte(digits[b>>4])
			encoded.WriteByte(digits[b&15])
		}
	}
	return encoded.String()
}

func s3SHA256(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func s3HMAC(key []byte, value string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(value))
	return mac.Sum(nil)
}

func s3DNSName(host string) bool {
	if len(host) > 253 {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if !s3DNSLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func s3Authority(host, port string) string {
	if port != "443" {
		return net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		return "[" + host + "]"
	}
	return host
}

func s3EndpointHost(endpoint string) (string, string, error) {
	invalid := errors.New("s3: endpoint must be a public HTTPS origin")
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Opaque != "" ||
		u.ForceQuery || u.RawQuery != "" || strings.Contains(endpoint, "#") ||
		(u.EscapedPath() != "" && u.EscapedPath() != "/") {
		return "", "", invalid
	}
	hostname := u.Hostname()
	port := u.Port()
	if port == "" {
		if u.Host != s3Authority(hostname, "443") {
			return "", "", invalid
		}
		port = "443"
	} else {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 || u.Host != net.JoinHostPort(hostname, port) {
			return "", "", invalid
		}
		port = strconv.FormatUint(number, 10)
	}
	host := strings.ToLower(strings.TrimSuffix(hostname, "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		if !s3PublicIP(ip) {
			return "", "", invalid
		}
		return ip.Unmap().String(), port, nil
	}
	lastDot := strings.LastIndexByte(host, '.')
	if !s3DNSName(host) || lastDot < 0 || host[lastDot+1] < 'a' || host[lastDot+1] > 'z' {
		return "", "", invalid
	}
	return host, port, nil
}

type s3IPResolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

func s3PinnedDial(host, port string, resolver s3IPResolver, dial func(context.Context, string, string) (net.Conn, error)) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "tcp" || address != net.JoinHostPort(host, port) {
			return nil, errors.New("s3: unexpected HTTPS destination")
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()

		// Resolve an absolute name so the system search suffix cannot change the target.
		var addresses []netip.Addr
		var err error
		if ip, parseErr := netip.ParseAddr(host); parseErr == nil {
			addresses = []netip.Addr{ip}
		} else {
			addresses, err = resolver.LookupNetIP(ctx, "ip", host+".")
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err != nil || len(addresses) == 0 {
			return nil, errors.New("s3: endpoint resolution failed")
		}
		for _, ip := range addresses {
			if !s3PublicIP(ip) {
				return nil, errors.New("s3: endpoint resolved to a non-public address")
			}
		}
		for _, ip := range addresses {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			conn, err := dial(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
			if err == nil {
				return conn, nil
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, errors.New("s3: HTTPS connection failed")
	}
}

var s3GlobalIPv6 = netip.MustParsePrefix("2000::/3")

var s3SpecialNetworks = func() []netip.Prefix {
	networks := []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.31.196.0/24", "192.52.193.0/24",
		"192.88.99.0/24", "192.175.48.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"2001::/23", "2001:db8::/32", "2002::/16", "2620:4f:8000::/48", "3fff::/20",
	}
	prefixes := make([]netip.Prefix, 0, len(networks))
	for _, network := range networks {
		prefixes = append(prefixes, netip.MustParsePrefix(network))
	}
	return prefixes
}()

func s3PublicIP(ip netip.Addr) bool {
	if ip.Zone() != "" {
		return false
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is6() && !s3GlobalIPv6.Contains(ip) {
		return false
	}
	for _, prefix := range s3SpecialNetworks {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}
