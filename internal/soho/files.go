package soho

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/stepaninn/soho-adapter/internal/privatefs"
)

type DownloadOptions struct {
	AllowedHosts []string
	MaxBytes     int64
	Timeout      time.Duration
}

const sohoSelectelHost = "0511e607-0c12-4306-b663-167f2a1c7f7d.selstorage.ru"

type Downloader struct {
	client   *http.Client
	hosts    map[string]bool
	maxBytes int64
}

type DownloadResult struct {
	FinalURL   string
	Text       string
	Links      []MaterialReference
	Images     []Attachment
	Attachment Attachment
	Path       string
	Bytes      int64
	MIMEType   string
	State      string
	Error      string
}

func NewDownloader(options DownloadOptions) (*Downloader, error) {
	if options.MaxBytes <= 0 || options.MaxBytes > 1<<30 || options.Timeout <= 0 || len(options.AllowedHosts) == 0 {
		return nil, fmt.Errorf("download requires trusted hosts, a positive timeout and size limit up to 1 GiB")
	}
	hosts := make(map[string]bool)
	for _, host := range options.AllowedHosts {
		host = strings.ToLower(strings.TrimSpace(host))
		if host == "" || strings.ContainsAny(host, "/:@*?#") || strings.HasSuffix(host, ".") || net.ParseIP(host) != nil {
			return nil, fmt.Errorf("invalid trusted download host")
		}
		hosts[host] = true
	}
	transport := &http.Transport{
		// Разрешаем только публичные адреса и подключаемся к проверенному IP
		DialContext:           dialPublic,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		DisableCompression:    true,
	}
	return &Downloader{hosts: hosts, maxBytes: options.MaxBytes, client: &http.Client{Transport: transport, Timeout: options.Timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (d *Downloader) Close() { d.client.CloseIdleConnections() }

func publicAddress(address netip.Addr) bool {
	address = address.Unmap()
	if !address.IsGlobalUnicast() || address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() {
		return false
	}
	if address.Is6() && !netip.MustParsePrefix("2000::/3").Contains(address) {
		return false
	}
	for _, block := range []string{"0.0.0.0/8", "192.88.99.0/24", "3fff::/20", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "2001:db8::/32", "2001::/23", "2002::/16", "64:ff9b::/96"} {
		if netip.MustParsePrefix(block).Contains(address) {
			return false
		}
	}
	return true
}

func dialPublic(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("invalid download address")
	}
	addresses, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil || len(addresses) == 0 {
		return nil, fmt.Errorf("cannot resolve download host")
	}
	for _, ip := range addresses {
		if !publicAddress(ip) {
			return nil, fmt.Errorf("download host resolves to a restricted address")
		}
	}
	var dialer net.Dialer
	for _, ip := range addresses {
		connection, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return connection, nil
		}
	}
	return nil, fmt.Errorf("cannot connect to download host")
}

func (d *Downloader) validateURL(raw string, publicResource bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" || (u.Port() != "" && u.Port() != "443") {
		return fmt.Errorf("resource URL must use HTTPS without credentials on port 443")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if address, err := netip.ParseAddr(host); err == nil && !publicAddress(address) {
		return fmt.Errorf("resource URL points to a restricted address")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") {
		return fmt.Errorf("resource URL points to a local host")
	}
	if !publicResource && !d.hosts[strings.ToLower(u.Hostname())] {
		return fmt.Errorf("attachment host is not allowed")
	}
	return nil
}

func PrivateDirectory(path string) error {
	return privatefs.Directory(path)
}

func (d *Downloader) DownloadAttachment(ctx context.Context, attachment Attachment, directory string) (DownloadResult, error) {
	return d.downloadResource(ctx, attachment, directory, false)
}

func (d *Downloader) FetchLink(ctx context.Context, reference MaterialReference, directory string) (DownloadResult, error) {
	if reference.Purpose != "external-link" {
		return DownloadResult{}, fmt.Errorf("resource is not an external link")
	}
	return d.downloadResource(ctx, Attachment{MaterialReference: reference}, directory, true)
}

func (d *Downloader) downloadResource(ctx context.Context, attachment Attachment, directory string, allowHTML bool) (DownloadResult, error) {
	result := DownloadResult{Attachment: attachment, State: "failed"}
	fail := func(message string) (DownloadResult, error) {
		result.Error = message
		result.Attachment.State = result.State
		result.Attachment.FetchError = message
		if err := ctx.Err(); err != nil {
			return result, fmt.Errorf("download canceled: %w", err)
		}
		return result, errors.New(message)
	}
	if err := ctx.Err(); err != nil {
		return fail("download canceled")
	}
	if attachment.Purpose != "file" && attachment.Purpose != "inline-image" && !(allowHTML && attachment.Purpose == "external-link") {
		return fail("resource is not a downloadable attachment")
	}
	requestURL := attachment.URL
	// Ссылки и изображения доступны с публичных хостов без сессии SOHO
	publicResource := allowHTML || attachment.Purpose == "inline-image"
	if allowHTML {
		if parsed, err := url.Parse(requestURL); err == nil {
			parsed.Fragment = ""
			requestURL = parsed.String()
		}
	}
	if err := d.validateURL(requestURL, publicResource); err != nil {
		return fail(err.Error())
	}
	if attachment.Name == "." || attachment.Name == ".." || strings.ContainsAny(attachment.Name, "/\\\x00\r\n") || filepath.IsAbs(attachment.Name) {
		return fail("unsafe attachment name")
	}
	if attachment.Size != nil && (*attachment.Size < 0 || *attachment.Size > d.maxBytes) {
		return fail("attachment metadata exceeds size limit")
	}
	if attachment.MIMEType != "" && !supportedMIME(attachment.MIMEType) {
		result.State = "unsupported"
		return fail("unsupported attachment MIME type")
	}
	if err := PrivateDirectory(directory); err != nil {
		return fail(err.Error())
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return fail("cannot open output directory")
	}
	defer root.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return fail("cannot create download request")
	}
	// Отдельный клиент не содержит токен, cookie и контекст организации
	requestClient := d.client
	if publicResource {
		clone := *d.client
		clone.CheckRedirect = func(next *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("linked page redirect limit exceeded")
			}
			if err := d.validateURL(next.URL.String(), true); err != nil {
				return err
			}
			for _, header := range []string{"Authorization", "Cookie", "x-procraft-org", "Referer"} {
				next.Header.Del(header)
			}
			return nil
		}
		requestClient = &clone
	}
	response, err := requestClient.Do(req)
	if err != nil {
		return fail("attachment request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fail(fmt.Sprintf("attachment returned HTTP %d", response.StatusCode))
	}
	if response.ContentLength > d.maxBytes {
		return fail("attachment exceeds size limit")
	}
	temporary := ".part-" + rand.Text()
	file, err := root.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fail("cannot create temporary attachment")
	}
	defer root.Remove(temporary)
	defer file.Close()
	count, err := io.Copy(file, io.LimitReader(response.Body, d.maxBytes+1))
	if err != nil {
		return fail("cannot read attachment body")
	}
	if count > d.maxBytes {
		return fail("attachment exceeds size limit")
	}
	if err := ctx.Err(); err != nil {
		return fail("download canceled")
	}
	if attachment.Size != nil && count != *attachment.Size {
		return fail("attachment size differs from metadata")
	}
	if response.ContentLength >= 0 && count != response.ContentLength {
		return fail("attachment size differs from Content-Length")
	}
	if err := file.Close(); err != nil {
		return fail("cannot finish attachment write")
	}
	saved, err := root.Open(temporary)
	if err != nil {
		return fail("cannot inspect attachment")
	}
	header := make([]byte, 512)
	n, readErr := saved.Read(header)
	saved.Close()
	if readErr != nil && readErr != io.EOF {
		return fail("cannot inspect attachment signature")
	}
	actual, _, _ := mime.ParseMediaType(http.DetectContentType(header[:n]))
	if bytes.HasPrefix(header[:n], []byte("%PDF-")) {
		actual = "application/pdf"
	}
	if !supportedMIME(actual) && !(allowHTML && (actual == "text/html" || actual == "text/plain")) {
		result.State = "unsupported"
		return fail("unsupported attachment signature")
	}
	if attachment.Purpose == "inline-image" && actual == "application/pdf" {
		return fail("inline image is not an image")
	}
	if strings.HasPrefix(actual, "text/plain;") {
		actual = "text/plain"
	}
	// SOHO's Selectel storage can return WebP bytes with JPEG metadata and headers.
	jpegLabelForWebP := actual == "image/webp" && attachment.Purpose == "file" && strings.EqualFold(req.URL.Hostname(), sohoSelectelHost)
	declared := response.Header.Get("Content-Type")
	if declared != "" {
		mediaType, parameters, err := mime.ParseMediaType(declared)
		if allowHTML && (actual == "text/html" || actual == "text/plain") {
			charset := strings.ToLower(parameters["charset"])
			if charset != "" && charset != "utf-8" && charset != "us-ascii" {
				return fail("unsupported linked page charset")
			}
		}
		if err != nil || (mediaType != "application/octet-stream" && mediaType != actual && !(jpegLabelForWebP && mediaType == "image/jpeg")) {
			return fail("attachment Content-Type differs from signature")
		}
	}
	if attachment.MIMEType != "" && attachment.MIMEType != actual && !(jpegLabelForWebP && attachment.MIMEType == "image/jpeg") {
		return fail("attachment metadata MIME differs from signature")
	}
	extension := map[string]string{"application/pdf": ".pdf", "image/png": ".png", "image/jpeg": ".jpg", "image/webp": ".webp", "text/html": ".html.txt", "text/plain": ".txt"}[actual]
	if allowHTML && (actual == "text/html" || actual == "text/plain") {
		source, err := root.ReadFile(temporary)
		if err != nil {
			return fail("cannot read saved page")
		}
		if !utf8.Valid(source) {
			return fail("linked page is not UTF-8")
		}
		result.Text = string(source)
		if actual == "text/html" {
			text, links, images, err := extractHTML(string(source))
			if err != nil {
				return fail("cannot parse linked page")
			}
			result.Text = text
			base, _ := url.Parse(requestURL)
			if response.Request != nil && response.Request.URL != nil {
				base = response.Request.URL
			}
			base = linkedPageBase(string(source), base)
			childReference := func(raw, purpose string) MaterialReference {
				reference := attachment.MaterialReference
				if child, err := url.Parse(raw); err == nil {
					raw = base.ResolveReference(child).String()
				}
				reference.URL, reference.Purpose, reference.State = raw, purpose, "not-fetched"
				reference.ID = MaterialID(reference.ChatID, reference.MessageID, purpose, raw)
				return reference
			}
			for _, link := range links {
				result.Links = append(result.Links, childReference(link, "external-link"))
			}
			for _, image := range images {
				result.Images = append(result.Images, Attachment{MaterialReference: childReference(image, "inline-image")})
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return fail("download canceled")
	}
	name := "attachment-" + rand.Text() + extension
	// Публикуем файл атомарно без перезаписи существующего пути
	if err := root.Link(temporary, name); err != nil {
		return fail("cannot publish attachment")
	}
	result.Path, result.Bytes, result.MIMEType, result.State = filepath.Join(directory, name), count, actual, "downloaded"
	result.Attachment.State = "downloaded"
	if response.Request != nil && response.Request.URL != nil {
		result.FinalURL = response.Request.URL.String()
	}
	return result, nil
}

func supportedMIME(value string) bool {
	return value == "application/pdf" || value == "image/png" || value == "image/jpeg" || value == "image/webp"
}

// Подтверждённые файловые хосты SOHO для обычного скачивания
func DefaultResourceHosts() []string {
	return []string{"app-uploads-prod.storage.yandexcloud.net", sohoSelectelHost}
}
