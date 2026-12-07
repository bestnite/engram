package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// staticBodyPayload is a body large enough to be offered as a gzip variant and repetitive enough that the coding
// shrinks it by several times.
func staticBodyPayload() []byte {
	return []byte(strings.Repeat("<div class=\"card\">front</div>", 400))
}

// serveBody answers one request with a single static body and returns the recorded response.
func serveBody(t *testing.T, method, target string, headers map[string]string, contentType, etag string, body *staticBody) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	router := gin.New()
	handler := func(c *gin.Context) { serveStaticBody(c, contentType, etag, body) }
	router.GET("/asset", handler)
	router.HEAD("/asset", handler)
	req := httptest.NewRequest(method, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// TestServeStaticBodyNegotiatesGzip pins which requests receive the compressed representation and what the response
// says about it. The coding is chosen from Accept-Encoding alone, and Vary is written on both variants so a shared
// cache keys on the request header.
func TestServeStaticBodyNegotiatesGzip(t *testing.T) {
	payload := staticBodyPayload()
	cases := []struct {
		name       string
		header     string
		hasHeader  bool
		wantCoding bool
	}{
		{name: "header absent", header: "", hasHeader: false, wantCoding: false},
		{name: "gzip accepted", header: "gzip", hasHeader: true, wantCoding: true},
		{name: "gzip after another coding", header: "br, gzip", hasHeader: true, wantCoding: true},
		{name: "gzip refused with q=0", header: "gzip;q=0", hasHeader: true, wantCoding: false},
		{name: "only another coding", header: "br", hasHeader: true, wantCoding: false},
		{name: "wildcard accepts", header: "*", hasHeader: true, wantCoding: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := newStaticBody("text/javascript; charset=utf-8", payload)
			headers := map[string]string{}
			if tc.hasHeader {
				headers["Accept-Encoding"] = tc.header
			}
			rec := serveBody(t, http.MethodGet, "/asset", headers, "text/javascript; charset=utf-8", `"abc123"`, &body)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", rec.Code)
			}
			if vary := rec.Header().Get("Vary"); !strings.Contains(vary, "Accept-Encoding") {
				t.Errorf("Vary = %q, want it to name Accept-Encoding", vary)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
				t.Errorf("Cache-Control = %q, want the immutable policy", cc)
			}

			coding := rec.Header().Get("Content-Encoding")
			etag := rec.Header().Get("ETag")
			if !tc.wantCoding {
				if coding != "" {
					t.Errorf("Content-Encoding = %q, want no coding", coding)
				}
				if etag != `"abc123"` {
					t.Errorf("ETag = %q, want the identity tag", etag)
				}
				if !bytes.Equal(rec.Body.Bytes(), payload) {
					t.Error("identity body does not match the served content")
				}
				if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(payload)) {
					t.Errorf("Content-Length = %q, want %q", got, strconv.Itoa(len(payload)))
				}
				return
			}

			if coding != gzipEncoding {
				t.Fatalf("Content-Encoding = %q, want gzip", coding)
			}
			if etag != `"abc123-gzip"` {
				t.Errorf("ETag = %q, want the gzip variant tag", etag)
			}
			if !bytes.Equal(gunzipBody(t, rec), payload) {
				t.Error("decompressed body does not match the served content")
			}
			if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(rec.Body.Len()) {
				t.Errorf("Content-Length = %q, want the compressed length %d", got, rec.Body.Len())
			}
			if rec.Body.Len() >= len(payload) {
				t.Errorf("compressed body is %d bytes for a %d byte payload, want it smaller", rec.Body.Len(), len(payload))
			}
		})
	}
}

// TestServeStaticBodyKeepsVariantsApartOnConditionalRequest asserts a conditional request is answered against the
// variant it would have received: an entity tag from one representation never revalidates the other, because a 304
// tells the client to keep the body it stored while adopting the headers of the response.
func TestServeStaticBodyKeepsVariantsApartOnConditionalRequest(t *testing.T) {
	payload := staticBodyPayload()
	body := newStaticBody("text/css", payload)
	gzipHeader := map[string]string{"Accept-Encoding": "gzip"}

	gz := serveBody(t, http.MethodGet, "/asset", gzipHeader, "text/css", `"v1"`, &body)
	identity := serveBody(t, http.MethodGet, "/asset", nil, "text/css", `"v1"`, &body)
	gzTag, identityTag := gz.Header().Get("ETag"), identity.Header().Get("ETag")
	if gzTag == identityTag {
		t.Fatalf("both variants carry the entity tag %q, want one tag per representation", gzTag)
	}

	cases := []struct {
		name          string
		headers       map[string]string
		wantStatus    int
		wantCoding    string
		wantPlainBody bool
	}{
		{
			name:       "gzip tag under gzip",
			headers:    map[string]string{"Accept-Encoding": "gzip", "If-None-Match": gzTag},
			wantStatus: http.StatusNotModified,
		},
		{
			name:       "identity tag under identity",
			headers:    map[string]string{"If-None-Match": identityTag},
			wantStatus: http.StatusNotModified,
		},
		{
			name:       "identity tag under gzip",
			headers:    map[string]string{"Accept-Encoding": "gzip", "If-None-Match": identityTag},
			wantStatus: http.StatusOK,
			wantCoding: gzipEncoding,
		},
		{
			name:          "gzip tag under identity",
			headers:       map[string]string{"If-None-Match": gzTag},
			wantStatus:    http.StatusOK,
			wantPlainBody: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveBody(t, http.MethodGet, "/asset", tc.headers, "text/css", `"v1"`, &body)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}
			if tc.wantStatus == http.StatusNotModified {
				if rec.Body.Len() != 0 {
					t.Errorf("304 body is %d bytes, want none", rec.Body.Len())
				}
				return
			}
			if coding := rec.Header().Get("Content-Encoding"); coding != tc.wantCoding {
				t.Errorf("Content-Encoding = %q, want %q", coding, tc.wantCoding)
			}
			if tc.wantPlainBody && !bytes.Equal(rec.Body.Bytes(), payload) {
				t.Error("identity body does not match the served content")
			}
		})
	}
}

// TestServeStaticBodyAnswersHeadWithTheGetHeaders asserts a HEAD answer describes the body a GET would return and
// carries none of it: same status, same validators, same length, empty body.
func TestServeStaticBodyAnswersHeadWithTheGetHeaders(t *testing.T) {
	payload := staticBodyPayload()
	for _, accept := range []string{"", "gzip"} {
		t.Run("accept="+accept, func(t *testing.T) {
			body := newStaticBody("text/html; charset=utf-8", payload)
			headers := map[string]string{}
			if accept != "" {
				headers["Accept-Encoding"] = accept
			}
			getRec := serveBody(t, http.MethodGet, "/asset", headers, "text/html; charset=utf-8", `"h1"`, &body)
			headRec := serveBody(t, http.MethodHead, "/asset", headers, "text/html; charset=utf-8", `"h1"`, &body)

			if headRec.Code != http.StatusOK {
				t.Fatalf("HEAD status = %d, want 200", headRec.Code)
			}
			if headRec.Body.Len() != 0 {
				t.Errorf("HEAD body is %d bytes, want none", headRec.Body.Len())
			}
			for _, header := range []string{"ETag", "Content-Encoding", "Content-Type", "Cache-Control", "Vary"} {
				if got, want := headRec.Header().Get(header), getRec.Header().Get(header); got != want {
					t.Errorf("HEAD %s = %q, want the GET value %q", header, got, want)
				}
			}
			if got, want := headRec.Header().Get("Content-Length"), getRec.Header().Get("Content-Length"); got != want {
				t.Errorf("HEAD Content-Length = %q, want the GET length %q", got, want)
			}
		})
	}
}

// TestServeStaticBodyNeverCompressesWhatWouldNotShrink asserts bodies that are already compressed or too small to pay
// for the coding are served as they are, and that they carry no Vary: nothing about the response depends on
// Accept-Encoding.
func TestServeStaticBodyNeverCompressesWhatWouldNotShrink(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		payload     []byte
	}{
		{name: "png", contentType: "image/png", payload: bytes.Repeat([]byte{0x89, 0x50, 0x4e, 0x47}, 2000)},
		{name: "web font", contentType: "font/woff2", payload: bytes.Repeat([]byte{0x77, 0x4f, 0x46, 0x32}, 2000)},
		{name: "small text", contentType: "text/css", payload: []byte("body{margin:0}")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := newStaticBody(tc.contentType, tc.payload)
			rec := serveBody(t, http.MethodGet, "/asset", map[string]string{"Accept-Encoding": "gzip"}, tc.contentType, `"x"`, &body)
			if coding := rec.Header().Get("Content-Encoding"); coding != "" {
				t.Errorf("Content-Encoding = %q, want none", coding)
			}
			if vary := rec.Header().Get("Vary"); vary != "" {
				t.Errorf("Vary = %q, want none", vary)
			}
			if !bytes.Equal(rec.Body.Bytes(), tc.payload) {
				t.Error("served body does not match the asset")
			}
		})
	}
}

// TestGzipVariantETag pins the shape of the compressed validator: a quoted tag that differs from the identity tag and
// survives tagging a value that is not quoted.
func TestGzipVariantETag(t *testing.T) {
	if got, want := gzipVariantETag(`"abc"`), `"abc-gzip"`; got != want {
		t.Errorf("gzipVariantETag(quoted) = %q, want %q", got, want)
	}
	if got, want := gzipVariantETag("abc"), "abc-gzip"; got != want {
		t.Errorf("gzipVariantETag(unquoted) = %q, want %q", got, want)
	}
}

// request answers one request against a full test server and returns the recorded response.
func request(t *testing.T, srv *Server, method, target string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

// largestShellScript returns the hashed URL and content of the biggest JavaScript asset in the embedded build.
func largestShellScript(t *testing.T, srv *Server) (string, []byte) {
	t.Helper()
	var path string
	var data []byte
	for p, a := range srv.shell.assets {
		if !strings.HasPrefix(p, "assets/") || !strings.HasSuffix(p, ".js") {
			continue
		}
		if len(a.data) > len(data) {
			path, data = "/"+p, a.data
		}
	}
	if path == "" {
		t.Fatal("the embedded build has no hashed script asset")
	}
	return path, data
}

// TestShellAssetsAreServedCompressed is the acceptance point for the review page's largest asset: the SPA entry chunk
// leaves the server gzip-encoded when the client accepts the coding, and it decompresses to the file the build
// produced.
func TestShellAssetsAreServedCompressed(t *testing.T) {
	srv := newRenderServer(t, nil)
	target, plain := largestShellScript(t, srv)
	if len(plain) < 100_000 {
		t.Fatalf("largest script is %d bytes, want the measured multi-hundred-kilobyte bundle", len(plain))
	}

	rec := get(t, srv, target, map[string]string{"Accept-Encoding": "gzip"})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200", target, rec.Code)
	}
	if coding := rec.Header().Get("Content-Encoding"); coding != gzipEncoding {
		t.Fatalf("GET %s Content-Encoding = %q, want gzip", target, coding)
	}
	if !bytes.Equal(gunzipBody(t, rec), plain) {
		t.Errorf("GET %s decompressed body does not match the built asset", target)
	}
	// The bundle measured at about 29% of its size under gzip.BestCompression; half is a loose bound that still
	// fails if the coding silently stops being applied.
	if rec.Body.Len()*2 >= len(plain) {
		t.Errorf("GET %s compressed to %d bytes of %d, want well under half", target, rec.Body.Len(), len(plain))
	}

	// The reported bug: HEAD on a hashed asset answered 404 while GET answered 200.
	headRec := request(t, srv, http.MethodHead, target, map[string]string{"Accept-Encoding": "gzip"})
	if headRec.Code != http.StatusOK {
		t.Fatalf("HEAD %s status = %d, want 200", target, headRec.Code)
	}
	if headRec.Body.Len() != 0 {
		t.Errorf("HEAD %s body is %d bytes, want none", target, headRec.Body.Len())
	}
	if got, want := headRec.Header().Get("Content-Length"), rec.Header().Get("Content-Length"); got != want {
		t.Errorf("HEAD %s Content-Length = %q, want the GET length %q", target, got, want)
	}
	if got, want := headRec.Header().Get("ETag"), rec.Header().Get("ETag"); got != want {
		t.Errorf("HEAD %s ETag = %q, want the GET tag %q", target, got, want)
	}

	// A head request for a missing asset stays a miss.
	if missing := request(t, srv, http.MethodHead, "/assets/missing-bundle.js", nil); missing.Code != http.StatusNotFound {
		t.Errorf("HEAD of a missing asset status = %d, want 404", missing.Code)
	}
}

// TestMathJaxAndStaticTreeAreServedCompressed asserts the second large payload, the vendored MathJax bundle on its
// stable path, is compressed too, and that the static tree answers HEAD.
func TestMathJaxAndStaticTreeAreServedCompressed(t *testing.T) {
	srv := newRenderServer(t, nil)
	const target = "/static/mathjax/tex-chtml-full.js"
	plain := []byte(srv.assets.body("js/mathjax/tex-chtml-full.js"))
	if len(plain) < 1_000_000 {
		t.Fatalf("embedded MathJax is %d bytes, want the measured 1.3 MB bundle", len(plain))
	}

	rec := get(t, srv, target, map[string]string{"Accept-Encoding": "gzip"})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s status = %d, want 200", target, rec.Code)
	}
	if coding := rec.Header().Get("Content-Encoding"); coding != gzipEncoding {
		t.Fatalf("GET %s Content-Encoding = %q, want gzip", target, coding)
	}
	if !bytes.Equal(gunzipBody(t, rec), plain) {
		t.Errorf("GET %s decompressed body does not match the embedded bundle", target)
	}
	if rec.Body.Len()*3 >= len(plain) {
		t.Errorf("GET %s compressed to %d bytes of %d, want about a quarter", target, rec.Body.Len(), len(plain))
	}

	headRec := request(t, srv, http.MethodHead, target, map[string]string{"Accept-Encoding": "gzip"})
	if headRec.Code != http.StatusOK {
		t.Fatalf("HEAD %s status = %d, want 200", target, headRec.Code)
	}
	if headRec.Body.Len() != 0 {
		t.Errorf("HEAD %s body is %d bytes, want none", target, headRec.Body.Len())
	}

	// The content-hashed static route carries the same contract.
	hashedURL := srv.assets.URL("js/pwa.js")
	hashed := get(t, srv, hashedURL, map[string]string{"Accept-Encoding": "gzip"})
	if coding := hashed.Header().Get("Content-Encoding"); coding != gzipEncoding {
		t.Errorf("GET %s Content-Encoding = %q, want gzip", hashedURL, coding)
	}
	if headHashed := request(t, srv, http.MethodHead, hashedURL, nil); headHashed.Code != http.StatusOK {
		t.Errorf("HEAD %s status = %d, want 200", hashedURL, headHashed.Code)
	}
}

// TestFrameDocumentsAnswerHead asserts both sandboxed frame documents describe themselves on HEAD.
func TestFrameDocumentsAnswerHead(t *testing.T) {
	srv := newRenderServer(t, nil)
	for _, target := range []string{"/card-frame/v1", "/edit-frame/v1"} {
		getRec := get(t, srv, target, nil)
		if getRec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", target, getRec.Code)
		}
		headRec := request(t, srv, http.MethodHead, target, nil)
		if headRec.Code != http.StatusOK {
			t.Fatalf("HEAD %s status = %d, want 200", target, headRec.Code)
		}
		if headRec.Body.Len() != 0 {
			t.Errorf("HEAD %s body is %d bytes, want none", target, headRec.Body.Len())
		}
		if got, want := headRec.Header().Get("Content-Length"), getRec.Header().Get("Content-Length"); got != want {
			t.Errorf("HEAD %s Content-Length = %q, want the GET length %q", target, got, want)
		}
		if got, want := headRec.Header().Get("ETag"), getRec.Header().Get("ETag"); got != want {
			t.Errorf("HEAD %s ETag = %q, want the GET tag %q", target, got, want)
		}
	}
}
