package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	readability "codeberg.org/readeck/go-readability/v2"
	"github.com/JohannesKaufmann/html-to-markdown/v2"
	"github.com/JohannesKaufmann/html-to-markdown/v2/converter"
	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"

	"github.com/hmpippo/building-my-own-coding-agent/internal/api"
)

const (
	defaultMaxDownloadBytes int64 = 5 << 20                // cap raw response reads at 5 MiB
	defaultMaxOutputBytes         = api.MaxToolResultBytes // same cap the agent loop enforces
	webFetchUserAgent             = "byo-coding-agent/1.0 (web_fetch)"
	webFetchAccept                = "text/markdown, text/html;q=0.9, text/plain;q=0.8, application/json;q=0.5, */*;q=0.1"
)

var reBlankLines = regexp.MustCompile(`\n{3,}`)

type WebFetchTool struct {
	timeout     time.Duration
	maxDownload int64 // bytes; <= 0 uses defaultMaxDownloadBytes
	maxOutput   int   // bytes; <= 0 uses defaultMaxOutputBytes
}

func init() { Default.Register(&WebFetchTool{timeout: 30 * time.Second}) }

func (WebFetchTool) Definition() api.ToolDef {
	return api.ToolDef{
		Name: "web_fetch",
		Description: "Fetch a URL and return the page's readable content as Markdown. " +
			"HTML boilerplate (navigation, scripts, ads, footers) is stripped. " +
			"Large pages are truncated.",
		InputSchema: map[string]any{
			"url": map[string]any{
				"type":        "string",
				"description": "URL of the web page to fetch.",
			},
		},
		Required: []string{"url"},
	}
}

func (t WebFetchTool) Execute(ctx context.Context, rawInput string) (string, bool) {
	var in struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal([]byte(rawInput), &in); err != nil {
		return fmt.Sprintf("invalid tool input: %v", err), true
	}

	pageURL, err := url.Parse(strings.TrimSpace(in.URL))
	if err != nil || pageURL.Host == "" || (pageURL.Scheme != "http" && pageURL.Scheme != "https") {
		return fmt.Sprintf("invalid URL %q: must be an absolute http or https URL", in.URL), true
	}

	// Derive the timeout from the caller's context so a user interrupt
	// (parent cancel) aborts the request just as promptly as the deadline.
	ctx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL.String(), nil)
	if err != nil {
		return fmt.Sprintf("failed to build request: %v", err), true
	}
	req.Header.Set("User-Agent", webFetchUserAgent)
	req.Header.Set("Accept", webFetchAccept)

	resp, err := (&http.Client{}).Do(req)
	if err != nil {
		return fetchErr(ctx, t.timeout, "failed to fetch URL", err), true
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Sprintf("failed to fetch URL: status code %d", resp.StatusCode), true
	}

	finalURL := pageURL
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL
	}

	maxDownload := t.maxDownload
	if maxDownload <= 0 {
		maxDownload = defaultMaxDownloadBytes
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxDownload+1))
	if err != nil {
		return fetchErr(ctx, t.timeout, "failed to read response body", err), true
	}
	rawCapped := int64(len(data)) > maxDownload
	if rawCapped {
		data = data[:maxDownload]
	}

	contentType := resp.Header.Get("Content-Type")
	body := decodeBody(data, contentType)
	mediaType, _, _ := mime.ParseMediaType(contentType)
	if mediaType == "" {
		mediaType, _, _ = mime.ParseMediaType(http.DetectContentType(body))
	}
	mediaType = strings.ToLower(mediaType)

	maxOutput := t.maxOutput
	if maxOutput <= 0 {
		maxOutput = defaultMaxOutputBytes
	}

	switch {
	case mediaType == "text/html" || mediaType == "application/xhtml+xml":
		out := extractHTML(body, finalURL)
		return capContent(out, maxOutput, finalURL.String(), rawCapped, maxDownload), false
	case isTextContentType(mediaType):
		return capContent(string(body), maxOutput, finalURL.String(), rawCapped, maxDownload), false
	default:
		size := humanBytes(int64(len(data)))
		if rawCapped {
			size = "at least " + humanBytes(maxDownload)
		}
		return fmt.Sprintf("unsupported content type: %s (%s)", mediaType, size), true
	}
}

// decodeBody converts the response to UTF-8 using the charset from the
// Content-Type header, a BOM, or an in-document meta tag.
func decodeBody(data []byte, contentType string) []byte {
	r, err := charset.NewReader(bytes.NewReader(data), contentType)
	if err != nil {
		return data
	}
	out, err := io.ReadAll(r)
	if err != nil {
		return data
	}
	return out
}

func isTextContentType(mt string) bool {
	if strings.HasPrefix(mt, "text/") {
		return true
	}
	switch mt {
	case "application/json", "application/xml", "application/javascript",
		"application/x-yaml", "application/yaml":
		return true
	}
	return strings.HasSuffix(mt, "+json") || strings.HasSuffix(mt, "+xml")
}

// extractHTML runs Readability-style main-content extraction and converts
// the article to Markdown. If extraction fails or finds nothing, it falls
// back to converting the boilerplate-stripped body.
func extractHTML(body []byte, pageURL *url.URL) string {
	article, err := readability.FromReader(bytes.NewReader(body), pageURL)
	if err == nil && article.Node != nil {
		md, convErr := htmltomarkdown.ConvertNode(article.Node, converter.WithDomain(pageURL.String()))
		if convErr == nil {
			if content := cleanMarkdown(string(md)); content != "" {
				return renderHeader(article.Title(), pageURL.String(), article.SiteName(), article.Byline()) +
					content + "\n"
			}
		}
	}

	title, md := fallbackMarkdown(body, pageURL)
	header := renderHeader(title, pageURL.String(), "", "")
	if md == "" {
		return header + "no readable text could be extracted (the page may require JavaScript or contain no article content)"
	}
	return header + md + "\n"
}

// fallbackMarkdown strips obvious non-content elements from the whole
// document and converts what's left, including the page title.
func fallbackMarkdown(body []byte, pageURL *url.URL) (title, md string) {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return "", ""
	}
	if t := findElement(doc, "title"); t != nil {
		title = strings.TrimSpace(textContent(t))
	}
	stripElements(doc, map[string]bool{
		"script": true, "style": true, "noscript": true, "svg": true,
		"nav": true, "header": true, "footer": true, "aside": true,
		"form": true, "iframe": true, "template": true,
	})
	target := findElement(doc, "body")
	if target == nil {
		target = doc
	}
	raw, err := htmltomarkdown.ConvertNode(target, converter.WithDomain(pageURL.String()))
	if err != nil {
		return title, ""
	}
	return title, cleanMarkdown(string(raw))
}

func findElement(n *html.Node, tag string) *html.Node {
	if n.Type == html.ElementNode && n.Data == tag {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findElement(c, tag); found != nil {
			return found
		}
	}
	return nil
}

func textContent(n *html.Node) string {
	var sb strings.Builder
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.TextNode {
			sb.WriteString(node.Data)
		}
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return sb.String()
}

func stripElements(n *html.Node, tags map[string]bool) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == html.ElementNode && tags[c.Data] {
			n.RemoveChild(c)
		} else {
			stripElements(c, tags)
		}
		c = next
	}
}

func renderHeader(title, pageURL, site, byline string) string {
	var sb strings.Builder
	if title != "" {
		sb.WriteString("Title: " + title + "\n")
	}
	sb.WriteString("URL: " + pageURL + "\n")
	if site != "" {
		sb.WriteString("Site: " + site + "\n")
	}
	if byline != "" {
		sb.WriteString("Byline: " + byline + "\n")
	}
	sb.WriteString("\n")
	return sb.String()
}

func cleanMarkdown(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSpace(s)
	s = reBlankLines.ReplaceAllString(s, "\n\n")
	return s
}

// capContent bounds the tool result and tells the model exactly what was
// dropped so it can decide whether to fetch elsewhere or ask for more.
func capContent(s string, max int, source string, rawCapped bool, rawLimit int64) string {
	total := len(s)
	if total <= max {
		if !rawCapped {
			return s
		}
		return s + fmt.Sprintf("\n\n[truncated: download capped at %s from %s]",
			humanBytes(rawLimit), source)
	}

	cut := max
	if idx := strings.LastIndexByte(s[:max], '\n'); idx >= max*3/4 {
		cut = idx
	}
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}

	var marker strings.Builder
	fmt.Fprintf(&marker, "\n\n[truncated: showing first %s of %s from %s",
		humanBytes(int64(cut)), humanBytes(int64(total)), source)
	if rawCapped {
		fmt.Fprintf(&marker, "; download capped at %s", humanBytes(rawLimit))
	}
	marker.WriteString("]")
	return s[:cut] + marker.String()
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// fetchErr reports cancellation and timeout distinctly from ordinary
// transport errors so the model can tell why the fetch didn't finish.
func fetchErr(ctx context.Context, timeout time.Duration, prefix string, err error) string {
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled):
		return "web_fetch cancelled"
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Sprintf("web_fetch timed out after %v", timeout)
	default:
		return fmt.Sprintf("%s: %v", prefix, err)
	}
}
