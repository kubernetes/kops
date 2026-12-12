/*
Copyright The Kubernetes Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package dump

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	// maxSanitizedLineBytes bounds emitted line length so Frontier, Open-weight,
	// and specialized LLM/agent read tools never choke or truncate on giant single lines.
	maxSanitizedLineBytes = 4096

	// flushLineThreshold triggers an incremental wrap flush when an input line
	// has no newline for a long stretch, keeping memory usage O(1).
	flushLineThreshold = maxSanitizedLineBytes * 2

	defaultFileBufSize = 4 * 1024
)

var (
	newlineBytes         = []byte{'\n'}
	redactedPrivKeyBytes = []byte("[REDACTED PRIVATE KEY]")
	beginMarkerBytes     = []byte("-----BEGIN ")
	endMarkerBytes       = []byte("-----END ")
	privKeyMarkerBytes   = []byte("PRIVATE KEY-----")
	bearerUpperBytes     = []byte("Bearer ")
	bearerLowerBytes     = []byte("bearer ")
	basicBytes           = []byte("Basic ")
	awsSecretUpperBytes  = []byte("AWS_SECRET_ACCESS_KEY=")
	awsSecretLowerBytes  = []byte("aws_secret_access_key=")
	clientKeyDataBytes   = []byte("client-key-data: ")
)

type ansiState uint8

const (
	ansiNormal ansiState = iota
	ansiEsc
	ansiCSI
	ansiOSC
	ansiOSCEsc
)

// SanitizeWriter is a streaming io.Writer that cleans arbitrary command/log/console
// output into valid UTF-8 text safe for LLMs and AI coding agents:
//   - Strips ANSI escape sequences (CSI, OSC, and 2-byte ESC codes)
//   - Drops NUL and non-printable control bytes (keeping tab and newline)
//   - Resolves carriage-return progress overwrites
//   - Replaces invalid UTF-8 byte sequences with U+FFFD
//   - Redacts PEM private key blocks and Bearer/Basic authorization tokens
//   - Wraps lines exceeding maxSanitizedLineBytes at UTF-8 rune boundaries
type SanitizeWriter struct {
	dst io.Writer

	state        ansiState
	pendingCR    bool
	inPrivateKey bool
	privKeyLines int
	line         []byte
	utf8Carry    [utf8.UTFMax]byte
	utf8CarryLen int

	written int64
}

// NewSanitizeWriter wraps dst with streaming sanitization.
func NewSanitizeWriter(dst io.Writer) *SanitizeWriter {
	return &SanitizeWriter{
		dst: dst,
	}
}

// Reset reuses the SanitizeWriter and its internal line buffer for a new destination.
func (w *SanitizeWriter) Reset(dst io.Writer) {
	w.dst = dst
	w.state = ansiNormal
	w.pendingCR = false
	w.inPrivateKey = false
	w.privKeyLines = 0
	w.line = w.line[:0]
	w.utf8CarryLen = 0
	w.written = 0
}

// Written returns the number of sanitized bytes emitted to the underlying writer.
func (w *SanitizeWriter) Written() int64 {
	return w.written
}

func (w *SanitizeWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	var data []byte
	if w.utf8CarryLen > 0 {
		combined := make([]byte, w.utf8CarryLen+len(p))
		copy(combined, w.utf8Carry[:w.utf8CarryLen])
		copy(combined[w.utf8CarryLen:], p)
		w.utf8CarryLen = 0
		data = combined
	} else {
		data = p
	}

	n := len(data)
	for i := 0; i < n; {
		// Zero-copy coalesced fast path: emit runs of consecutive clean ASCII lines
		// directly to dst in a single Write without copying through w.line.
		if w.state == ansiNormal && !w.pendingCR && !w.inPrivateKey && len(w.line) == 0 {
			runStart := i
			runEnd := i
			for runEnd < n {
				nl := bytes.IndexByte(data[runEnd:], '\n')
				if nl < 0 || nl > maxSanitizedLineBytes {
					break
				}
				line := data[runEnd : runEnd+nl]
				if !isCleanSafeASCIILine(line) {
					break
				}
				runEnd += nl + 1
			}
			if runEnd > runStart {
				written, err := w.dst.Write(data[runStart:runEnd])
				w.written += int64(written)
				if err != nil {
					return len(p), err
				}
				i = runEnd
				continue
			}
		}

		b := data[i]

		if w.state != ansiNormal {
			i++
			switch w.state {
			case ansiEsc:
				switch b {
				case '[':
					w.state = ansiCSI
				case ']':
					w.state = ansiOSC
				default:
					w.state = ansiNormal
				}
			case ansiCSI:
				if b >= 0x40 && b <= 0x7E {
					w.state = ansiNormal
				}
			case ansiOSC:
				if b == 0x07 {
					w.state = ansiNormal
				} else if b == 0x1B {
					w.state = ansiOSCEsc
				}
			case ansiOSCEsc:
				if b == '\\' {
					w.state = ansiNormal
				} else if b != 0x1B {
					w.state = ansiOSC
				}
			}
			continue
		}

		// Bulk copy runs of clean printable ASCII bytes into w.line.
		if !w.pendingCR && b >= 0x20 && b < 0x7F {
			start := i
			i++
			maxRun := start + (flushLineThreshold - len(w.line))
			if maxRun > n {
				maxRun = n
			}
			for i < maxRun {
				c := data[i]
				if c < 0x20 || c >= 0x7F {
					break
				}
				i++
			}
			w.line = append(w.line, data[start:i]...)
			if len(w.line) >= flushLineThreshold {
				if err := w.flushPartialLine(); err != nil {
					return len(p), err
				}
			}
			continue
		}

		if b == 0x1B {
			w.state = ansiEsc
			i++
			continue
		}

		if b == '\r' {
			w.pendingCR = true
			i++
			continue
		}

		if b == '\n' {
			w.pendingCR = false
			i++
			if err := w.flushLine(true); err != nil {
				return len(p), err
			}
			continue
		}

		// Bare CR followed by non-LF resets the current line (progress bar overwrite).
		if w.pendingCR {
			w.line = w.line[:0]
			w.pendingCR = false
		}

		if b < utf8.RuneSelf {
			i++
			if b == '\t' || (b >= 0x20 && b != 0x7F) {
				w.line = append(w.line, b)
			}
		} else {
			rem := data[i:]
			if len(rem) < utf8.UTFMax && !utf8.FullRune(rem) {
				copy(w.utf8Carry[:], rem)
				w.utf8CarryLen = len(rem)
				break
			}
			r, size := utf8.DecodeRune(rem)
			if r == utf8.RuneError && size == 1 {
				w.line = utf8.AppendRune(w.line, utf8.RuneError)
				i++
			} else {
				if r >= 0xA0 {
					w.line = append(w.line, rem[:size]...)
				}
				i += size
			}
		}

		if len(w.line) >= flushLineThreshold {
			if err := w.flushPartialLine(); err != nil {
				return len(p), err
			}
		}
	}

	return len(p), nil
}

// isCleanSafeASCIILine checks in a single byte pass that line contains only clean
// printable ASCII (or tab) and none of the secret/key redaction prefixes.
func isCleanSafeASCIILine(line []byte) bool {
	n := len(line)
	for i := 0; i < n; i++ {
		b := line[i]
		if (b < 0x20 && b != '\t') || b >= 0x7F {
			return false
		}
		switch b {
		case '-':
			if i+11 <= n && line[i+1] == '-' && bytes.HasPrefix(line[i:], beginMarkerBytes) {
				return false
			}
		case 'B':
			if i+6 <= n && (line[i+1] == 'e' || line[i+1] == 'a') &&
				(bytes.HasPrefix(line[i:], bearerUpperBytes) || bytes.HasPrefix(line[i:], basicBytes)) {
				return false
			}
		case 'b':
			if i+7 <= n && line[i+1] == 'e' && bytes.HasPrefix(line[i:], bearerLowerBytes) {
				return false
			}
		case 'A':
			if i+22 <= n && line[i+1] == 'W' && bytes.HasPrefix(line[i:], awsSecretUpperBytes) {
				return false
			}
		case 'a':
			if i+22 <= n && line[i+1] == 'w' && bytes.HasPrefix(line[i:], awsSecretLowerBytes) {
				return false
			}
		case 'c':
			if i+17 <= n && line[i+1] == 'l' && bytes.HasPrefix(line[i:], clientKeyDataBytes) {
				return false
			}
		}
	}
	return true
}

// Flush emits any remaining buffered content.
func (w *SanitizeWriter) Flush() error {
	if w.utf8CarryLen > 0 {
		w.line = utf8.AppendRune(w.line, utf8.RuneError)
		w.utf8CarryLen = 0
	}
	w.pendingCR = false
	if len(w.line) > 0 {
		return w.flushLine(false)
	}
	return nil
}

func (w *SanitizeWriter) flushPartialLine() error {
	if w.handlePrivateKeyLine(w.line) {
		w.line = w.line[:0]
		return nil
	}
	redacted := redactLineCredentials(w.line)
	cut := safeUTF8Cut(redacted, maxSanitizedLineBytes)
	if err := w.emit(redacted[:cut], true); err != nil {
		return err
	}
	rem := redacted[cut:]
	w.line = append(w.line[:0], rem...)
	return nil
}

func (w *SanitizeWriter) flushLine(withNewline bool) error {
	if w.handlePrivateKeyLine(w.line) {
		w.line = w.line[:0]
		return nil
	}

	redacted := redactLineCredentials(w.line)
	w.line = w.line[:0]

	if len(redacted) == 0 {
		if withNewline {
			return w.emit(nil, true)
		}
		return nil
	}

	for len(redacted) > maxSanitizedLineBytes {
		cut := safeUTF8Cut(redacted, maxSanitizedLineBytes)
		if err := w.emit(redacted[:cut], true); err != nil {
			return err
		}
		redacted = redacted[cut:]
	}
	return w.emit(redacted, withNewline)
}

// maxPEMPrivateKeyLines bounds PEM redaction so an unmatched header mentioned in an
// error message can never swallow subsequent log lines. An RSA-4096 key is ~52 lines.
const maxPEMPrivateKeyLines = 100

func (w *SanitizeWriter) handlePrivateKeyLine(line []byte) bool {
	if !w.inPrivateKey {
		if bytes.Contains(line, beginMarkerBytes) && bytes.Contains(line, privKeyMarkerBytes) {
			w.inPrivateKey = true
			w.privKeyLines = 0
			_ = w.emit(redactedPrivKeyBytes, true)
			if bytes.Contains(line, endMarkerBytes) {
				w.inPrivateKey = false
			}
			return true
		}
		return false
	}
	if bytes.Contains(line, endMarkerBytes) && bytes.Contains(line, privKeyMarkerBytes) {
		w.inPrivateKey = false
		w.privKeyLines = 0
		return true
	}
	// Exit redaction immediately if the next line is not a PEM body/header line or
	// the block exceeds maxPEMPrivateKeyLines.
	if w.privKeyLines >= maxPEMPrivateKeyLines || !isPEMBodyOrHeaderLine(line) {
		w.inPrivateKey = false
		w.privKeyLines = 0
		return false
	}
	w.privKeyLines++
	return true
}

func isPEMBodyOrHeaderLine(line []byte) bool {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return true
	}
	// Encrypted PEM headers (e.g. "Proc-Type: 4,ENCRYPTED", "DEK-Info: AES-128-CBC,..."),
	// including when preceded by a journald/syslog timestamp prefix.
	if bytes.Contains(trimmed, []byte("Proc-Type:")) || bytes.Contains(trimmed, []byte("DEK-Info:")) {
		return true
	}
	// Unprefixed PEM body line: pure base64 up to 128 bytes.
	if bytes.IndexAny(trimmed, " \t") < 0 {
		return len(trimmed) <= 128 && isBase64Bytes(trimmed)
	}
	// Log-prefixed PEM body line (e.g. "Jan 01 00:00:00 host proc[1]: MIIEpA..."):
	// inspect the last whitespace-separated token and require either a full base64
	// chunk (>= 32 chars) or a padded final chunk (>= 4 chars ending in '=') so
	// ordinary English/numeric log tails ("important line 42") exit redaction immediately.
	lastSep := bytes.LastIndexAny(trimmed, " \t")
	tok := trimmed[lastSep+1:]
	if len(tok) > 128 || !isBase64Bytes(tok) {
		return false
	}
	return len(tok) >= 32 || (len(tok) >= 4 && tok[len(tok)-1] == '=')
}

func isBase64Bytes(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	for _, c := range b {
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '/' || c == '=') {
			return false
		}
	}
	return true
}

func (w *SanitizeWriter) emit(b []byte, newline bool) error {
	if len(b) > 0 {
		n, err := w.dst.Write(b)
		w.written += int64(n)
		if err != nil {
			return err
		}
	}
	if newline {
		n, err := w.dst.Write(newlineBytes)
		w.written += int64(n)
		if err != nil {
			return err
		}
	}
	return nil
}

// safeUTF8Cut returns the largest byte offset <= limit that does not split a UTF-8 rune.
func safeUTF8Cut(b []byte, limit int) int {
	if len(b) <= limit {
		return len(b)
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(b[cut]) {
		cut--
	}
	if cut == 0 {
		return limit
	}
	return cut
}

// redactLineCredentials redacts Bearer/Basic authorization tokens in-line without regex overhead.
func redactLineCredentials(line []byte) []byte {
	if !bytes.Contains(line, bearerUpperBytes) &&
		!bytes.Contains(line, bearerLowerBytes) &&
		!bytes.Contains(line, basicBytes) &&
		!bytes.Contains(line, awsSecretUpperBytes) &&
		!bytes.Contains(line, awsSecretLowerBytes) &&
		!bytes.Contains(line, clientKeyDataBytes) {
		return line
	}
	s := string(line)
	s = redactAfterPrefix(s, "Bearer ", 16)
	s = redactAfterPrefix(s, "bearer ", 16)
	s = redactAfterPrefix(s, "Authorization: Basic ", 12)
	s = redactAfterPrefix(s, "AWS_SECRET_ACCESS_KEY=", 16)
	s = redactAfterPrefix(s, "aws_secret_access_key=", 16)
	s = redactAfterPrefix(s, "client-key-data: ", 16)
	return []byte(s)
}

func redactAfterPrefix(s, prefix string, minTokenLen int) string {
	var out strings.Builder
	searchFrom := 0
	modified := false
	for {
		idx := strings.Index(s[searchFrom:], prefix)
		if idx < 0 {
			break
		}
		absIdx := searchFrom + idx
		tokStart := absIdx + len(prefix)
		tokEnd := tokStart
		for tokEnd < len(s) && isTokenChar(s[tokEnd]) {
			tokEnd++
		}
		if tokEnd-tokStart >= minTokenLen {
			if !modified {
				out.Grow(len(s))
				modified = true
			}
			out.WriteString(s[searchFrom:tokStart])
			out.WriteString("[REDACTED]")
			searchFrom = tokEnd
		} else {
			if modified {
				out.WriteString(s[searchFrom:tokEnd])
			}
			searchFrom = tokEnd
		}
	}
	if !modified {
		return s
	}
	out.WriteString(s[searchFrom:])
	return out.String()
}

func isTokenChar(c byte) bool {
	return (c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') ||
		c == '.' || c == '-' || c == '_' || c == '~' || c == '+' || c == '/' || c == '='
}

// SanitizeBytes sanitizes a byte slice into clean LLM-safe UTF-8 bytes.
func SanitizeBytes(in []byte) []byte {
	if len(in) == 0 {
		return nil
	}
	var buf bytes.Buffer
	buf.Grow(len(in))
	sw := NewSanitizeWriter(&buf)
	_, _ = sw.Write(in)
	_ = sw.Flush()
	return buf.Bytes()
}

// lazySanitizedFile creates the destination file only when non-empty sanitized
// bytes are produced, preventing 0-byte clutter files on empty/failed commands.
// It reuses a caller-owned bufio.Writer and SanitizeWriter across files to avoid
// per-file buffer allocations.
type lazySanitizedFile struct {
	path     string
	perm     os.FileMode
	dirReady bool

	file *os.File
	bw   *bufio.Writer
	sw   SanitizeWriter
}

func (lf *lazySanitizedFile) Reset(path string, perm os.FileMode, bw *bufio.Writer) {
	lf.path = path
	lf.perm = perm
	lf.dirReady = false
	lf.file = nil
	lf.bw = bw
	lf.sw.Reset(lf)
}

func (lf *lazySanitizedFile) SetDirReady(ready bool) {
	lf.dirReady = ready
}

// Write implements io.Writer as the underlying sink for SanitizeWriter.
func (lf *lazySanitizedFile) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if lf.file == nil {
		if !lf.dirReady {
			if err := os.MkdirAll(filepath.Dir(lf.path), 0o755); err != nil {
				return 0, err
			}
			lf.dirReady = true
		}
		f, err := os.OpenFile(lf.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, lf.perm)
		if err != nil {
			return 0, err
		}
		if lf.bw == nil {
			lf.bw = bufio.NewWriterSize(f, defaultFileBufSize)
		} else {
			lf.bw.Reset(f)
		}
		lf.file = f
	}
	return lf.bw.Write(p)
}

func (lf *lazySanitizedFile) WriteRaw(p []byte) (int, error) {
	return lf.sw.Write(p)
}

func (lf *lazySanitizedFile) Written() int64 {
	return lf.sw.Written()
}

func (lf *lazySanitizedFile) Close() error {
	flushErr := lf.sw.Flush()
	if lf.file == nil {
		return flushErr
	}
	bwErr := lf.bw.Flush()
	lf.bw.Reset(io.Discard)
	closeErr := lf.file.Close()
	lf.file = nil

	if flushErr != nil {
		return flushErr
	}
	if bwErr != nil {
		return bwErr
	}
	return closeErr
}

// Abort closes and removes a partially written file if an error occurred.
func (lf *lazySanitizedFile) Abort() {
	if lf.file == nil {
		return
	}
	lf.bw.Reset(io.Discard)
	_ = lf.file.Close()
	lf.file = nil
	_ = os.Remove(lf.path)
}
