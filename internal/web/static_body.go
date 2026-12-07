package web

import (
	"bytes"
	"compress/gzip"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

// minCompressibleBodySize is the smallest body that is offered as a gzip variant. The coding adds an 18-byte header
// and an eight-byte trailer, so below this size the saving is a few hundred bytes at most while the variant still
// occupies its own entry in a cache; a body under the limit is served as it is.
const minCompressibleBodySize = 1024

// gzipVariantETAGSuffix is inserted before the closing quote of the identity entity tag to name the gzip
// representation of the same body.
const gzipVariantETAGSuffix = "-gzip"

// staticBody is one immutable response body together with the gzip copy it is served from when the client accepts
// that coding.
//
// Nothing here changes after construction: every caller serves either a file embedded in the binary or a body named
// by a content hash, so one gzip copy stays valid for the life of the process. The copy is built on the first
// request that needs it rather than at startup, because a test server or a fresh process usually serves only some of
// the assets, and a release ships a few megabytes of text that no request may ever ask for.
type staticBody struct {
	data []byte
	// compressible is decided once from the content type and the size, and is independent of any request.
	compressible bool
	gzipOnce     sync.Once
	gzipData     []byte
}

// newStaticBody wraps one immutable body and decides whether a gzip variant is offered for it.
func newStaticBody(contentType string, data []byte) staticBody {
	return staticBody{
		data:         data,
		compressible: isCompressibleContentType(contentType) && len(data) >= minCompressibleBodySize,
	}
}

// gzipVariant returns the gzip copy of the body, building it on the first call. The result is nil when the body
// cannot be compressed, and the caller then serves the body as it is.
func (b *staticBody) gzipVariant() []byte {
	b.gzipOnce.Do(func() { b.gzipData = gzipBytes(b.data) })
	return b.gzipData
}

// gzipBytes returns data compressed at gzip.BestCompression, or nil when the compressor failed.
//
// The level is the one the JSON middleware uses and for the same reason: these bodies travel once per release to a
// client on a link where a published capture measured a 6 kB response taking 768 ms, so the smallest body is worth
// the encode time. Encoding happens once per process per body, so the slower level never reaches a later request.
func gzipBytes(data []byte) []byte {
	var buf bytes.Buffer
	// Text compresses to roughly a third at this level. The hint only avoids reallocations; the buffer grows on its
	// own when the estimate is wrong.
	buf.Grow(len(data)/3 + 64)
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		// gzip.BestCompression is a valid level, so this cannot happen; serving the identity body is the correct
		// fallback if it ever does.
		return nil
	}
	if _, err := zw.Write(data); err != nil {
		return nil
	}
	if err := zw.Close(); err != nil {
		return nil
	}
	return buf.Bytes()
}

// serveStaticBody writes one immutable static body, choosing the gzip variant when the request accepts that coding.
//
// Both variants carry their own entity tag. The coding is a property of the representation, so a tag that matched
// both would let a cache answer a request with the variant it did not store; a conditional request here is always
// answered against the variant this request would have received.
func serveStaticBody(c *gin.Context, contentType, etag string, body *staticBody) {
	h := c.Writer.Header()
	h.Set("Cache-Control", "public, max-age=31536000, immutable")
	h.Set("Content-Type", contentType)

	payload, validator := body.data, etag
	if body.compressible {
		// Vary is set on both variants, so a shared cache keys the entry on the request header instead of handing
		// the gzip body to a client that never asked for it.
		addVaryAcceptEncoding(h)
		if acceptsGzip(c.GetHeader(acceptEncodingHeader)) {
			if gz := body.gzipVariant(); gz != nil {
				payload, validator = gz, gzipVariantETag(etag)
				h.Set("Content-Encoding", gzipEncoding)
			}
		}
	}

	h.Set("ETag", validator)
	if c.GetHeader("If-None-Match") == validator {
		c.Status(http.StatusNotModified)
		return
	}

	// The length is set here instead of being left to the writer: a HEAD response carries no body, and the client
	// still needs the length the body would have had.
	h.Set("Content-Length", strconv.Itoa(len(payload)))
	if c.Request.Method == http.MethodHead {
		c.Status(http.StatusOK)
		return
	}
	_, _ = c.Writer.Write(payload)
}

// writeBodyOrHead writes a plain body, or answers a HEAD request with the headers that describe that body and no
// body at all.
//
// The frame documents are built per request (their <html lang> follows the request) and carry their own cache and
// content-security headers, so they cannot go through serveStaticBody; this is the part of that function they share:
// a HEAD answer that describes the same body a GET would return.
func writeBodyOrHead(c *gin.Context, contentType string, body []byte) {
	h := c.Writer.Header()
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.Itoa(len(body)))
	if c.Request.Method == http.MethodHead {
		c.Status(http.StatusOK)
		return
	}
	_, _ = c.Writer.Write(body)
}

// gzipVariantETag derives the entity tag of the gzip representation from the identity one. The result keeps the
// quoting of a valid entity tag and never equals the identity tag, so a client that stored one variant cannot
// revalidate it against the other.
func gzipVariantETag(identity string) string {
	if len(identity) >= 2 && strings.HasSuffix(identity, `"`) {
		return identity[:len(identity)-1] + gzipVariantETAGSuffix + `"`
	}
	return identity + gzipVariantETAGSuffix
}

// isCompressibleContentType reports whether a body of this media type is worth a gzip variant. Text formats and SVG
// shrink to a fraction of their size; images, web fonts and already-compressed archives grow by the coding, so the
// answer is false for them.
func isCompressibleContentType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	mediaType = strings.ToLower(mediaType)
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	switch mediaType {
	case "image/svg+xml", "application/json", "application/manifest+json", "application/javascript":
		return true
	}
	return false
}
