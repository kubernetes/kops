/*
Copyright 2026 The Kubernetes Authors.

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
	"errors"
	"io"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	// maxLogLineBytes is the maximum byte length of a single emitted line in
	// sanitized text output. Wrapping occurs at UTF-8 rune boundaries.
	maxLogLineBytes = 4096

	// redactionLookahead retains enough trailing bytes on an unfinished long
	// line to match any credential key name or PEM delimiter that straddles a
	// fragment boundary. Values themselves stream without buffering.
	redactionLookahead = 128

	// sanitizeBufSize is the pooled I/O buffer size used by sanitizeStream.
	sanitizeBufSize = 32 << 10

	// maxPEMLines bounds multi-line PEM private key redaction so an
	// unterminated header cannot suppress the remainder of a large log.
	maxPEMLines = 256

	// maxMultilineValueLines bounds indented/continued credential value
	// redaction across lines.
	maxMultilineValueLines = 16
)

const credentialNamePattern = `(?:authorization(?:[-_]?token)?|(?:aws[-_]?)?secret[-_]?access[-_]?key|client[-_]?key[-_]?data|token)`

var (
	privateKeyStartPattern = regexp.MustCompile(`^-----BEGIN [A-Z0-9 -]{0,40}?PRIVATE KEY(?: BLOCK)?-----`)
	privateKeyEndPattern   = regexp.MustCompile(`^-----END [A-Z0-9 -]{0,40}?PRIVATE KEY(?: BLOCK)?-----`)

	// credentialKeyPattern matches credential labels in HTTP headers, JSON
	// (including escaped quotes inside log fields), YAML, env assignments, and
	// CLI flags.
	credentialKeyPattern = regexp.MustCompile(
		`(?i)^(?:` + credentialNamePattern + `\\?["']?[ \t]*(?:,[ \t]*\\?["']?value\\?["']?[ \t]*)?[:=]` +
			`|(?:bearer|--token|--client-key-data|--aws-secret-access-key)[ \t])[ \t]*`,
	)
	authSchemePattern = regexp.MustCompile(`(?i)^(?:bearer|basic|token|negotiate)(?:[ \t]+|$)`)

	// envNamePattern and envValuePattern match multi-line Kubernetes env entries
	// where name and value appear on consecutive lines.
	envNamePattern  = regexp.MustCompile(`(?i)^(?:-[ \t]+)?["']?name["']?[ \t]*:[ \t]*["']?` + credentialNamePattern + `["']?,?[ \t]*$`)
	envValuePattern = regexp.MustCompile(`(?i)^[ \t]*["']?value["']?[ \t]*:[ \t]*`)

	redactionMarker = []byte("[REDACTED]")
	pemBeginPrefix  = []byte("-----BEGIN ")
	pemEndPrefix    = []byte("-----END ")

	// credFirstByte marks bytes that can begin a credential key or PEM header
	// so ordinary log bytes skip prefix checks with a single table lookup.
	credFirstByte = [256]bool{
		'-': true,
		'a': true, 'A': true,
		'b': true, 'B': true,
		'c': true, 'C': true,
		's': true, 'S': true,
		't': true, 'T': true,
	}

	sanitizeStatePool = sync.Pool{
		New: func() any {
			return &sanitizeState{
				writer: bufio.NewWriterSize(io.Discard, sanitizeBufSize),
			}
		},
	}

	sanitizeWriterPool = sync.Pool{
		New: func() any {
			return bufio.NewWriterSize(io.Discard, sanitizeBufSize)
		},
	}
)

type sanitizeState struct {
	raw    [sanitizeBufSize]byte
	line   [maxLogLineBytes + redactionLookahead + utf8.UTFMax]byte
	writer *bufio.Writer
}

// sanitizeText normalizes and redacts s in a single pass.
func sanitizeText(s string) string {
	if s == "" {
		return ""
	}
	var out strings.Builder
	out.Grow(len(s))
	// Neither strings.Reader nor strings.Builder can return an error.
	_ = sanitizeStream(&out, strings.NewReader(s))
	return out.String()
}

// sanitizeStream copies text from src to dst in a single bounded-memory pass.
// It guarantees valid UTF-8, strips ANSI escape sequences and unwanted control
// characters, resolves carriage-return progress overwrites, redacts known
// credentials, and wraps lines exceeding maxLogLineBytes at UTF-8 rune
// boundaries. If src returns an error mid-stream, any already-read data is
// flushed to dst before the error is returned.
func sanitizeStream(dst io.Writer, src io.Reader) error {
	st := sanitizeStatePool.Get().(*sanitizeState)
	st.writer.Reset(dst)
	defer func() {
		st.writer.Reset(io.Discard)
		sanitizeStatePool.Put(st)
	}()

	rawBuf := st.raw[:]
	s := logSanitizer{out: st.writer}
	line := st.line[:0]

	var pending [utf8.UTFMax]byte
	pendingLen := 0

	var escape terminalEscape
	var overwrite bool

	flushIfLong := func() error {
		if len(line) < maxLogLineBytes+redactionLookahead {
			return nil
		}
		consumed := s.filter(line, false)
		if s.err != nil {
			return s.err
		}
		line = line[:copy(line, line[consumed:])]
		return nil
	}

	finishLine := func() error {
		s.filter(line, true)
		if s.err != nil {
			return s.err
		}
		// Collapse a multi-line private key into a single marker.
		if !s.pem {
			if err := s.out.WriteByte('\n'); err != nil {
				s.err = err
				return err
			}
			s.column = 0
		}
		line = line[:0]
		escape = 0
		overwrite = false
		return nil
	}

	for {
		n, readErr := src.Read(rawBuf[pendingLen:])
		total := pendingLen + n
		pendingLen = 0
		chunk := rawBuf[:total]
		atEOF := readErr != nil

		for i := 0; i < len(chunk); {
			// Fast path: copy contiguous printable ASCII runs without per-byte
			// rune decoding when no escape sequence or CR overwrite is active.
			if escape == 0 && !overwrite {
				start := i
				maxCopy := (maxLogLineBytes + redactionLookahead) - len(line)
				limit := min(len(chunk), i+maxCopy)
				for i < limit {
					b := chunk[i]
					if (b >= 0x20 && b < 0x7f) || b == '\t' {
						i++
						continue
					}
					break
				}
				if i > start {
					line = append(line, chunk[start:i]...)
					if err := flushIfLong(); err != nil {
						return err
					}
					continue
				}
			}

			b := chunk[i]
			if b == '\n' {
				i++
				if err := finishLine(); err != nil {
					return err
				}
				continue
			}
			if b == '\r' {
				i++
				overwrite = true
				continue
			}

			// ASCII bytes outside printable range, or inside an escape sequence.
			if b < utf8.RuneSelf {
				i++
				r := rune(b)
				if (escape != 0 || b < 0x20 || b == 0x7f) && escape.drop(r) {
					continue
				}
				if overwrite {
					line = line[:0]
					overwrite = false
				}
				line = append(line, b)
				if err := flushIfLong(); err != nil {
					return err
				}
				continue
			}

			// Multi-byte UTF-8 sequence or invalid high byte.
			rem := chunk[i:]
			if !atEOF && len(rem) < utf8.UTFMax && !utf8.FullRune(rem) {
				pendingLen = copy(pending[:], rem)
				break
			}

			r, size := utf8.DecodeRune(rem)
			if r == utf8.RuneError && size == 1 {
				// Terminals can emit single-byte 8-bit C1 controls (CSI, OSC, ST)
				// instead of ESC-prefixed or UTF-8-encoded forms.
				if b == 0x9b || b == 0x9d || b == 0x9c {
					i++
					escape.drop(rune(b))
					continue
				}
				i++
				if escape != 0 && escape.drop(utf8.RuneError) {
					continue
				}
				if overwrite {
					line = line[:0]
					overwrite = false
				}
				line = utf8.AppendRune(line, utf8.RuneError)
				if err := flushIfLong(); err != nil {
					return err
				}
				continue
			}

			i += size
			if (escape != 0 || (r >= 0x80 && r <= 0x9f)) && escape.drop(r) {
				continue
			}
			if overwrite {
				line = line[:0]
				overwrite = false
			}
			line = append(line, rem[:size]...)
			if err := flushIfLong(); err != nil {
				return err
			}
		}

		if readErr != nil {
			s.filter(line, true)
			if errors.Is(readErr, io.EOF) {
				readErr = nil
			}
			// Preserve any partial output already sanitized before readErr.
			flushErr := s.out.Flush()
			if s.err != nil {
				return errors.Join(readErr, s.err)
			}
			return errors.Join(readErr, flushErr)
		}

		if pendingLen > 0 {
			copy(rawBuf[:pendingLen], pending[:pendingLen])
		}
	}
}

// terminalEscape tracks ECMA-48 CSI sequences, OSC/DCS/SOS/PM/APC control
// strings, and ESC intermediate sequences (0x20..0x2F). A newline always resets
// the parser in sanitizeStream so malformed sequences cannot hide later lines.
type terminalEscape rune

func (e *terminalEscape) drop(r rune) bool {
	switch {
	case r == '\x1b':
		*e = '\x1b'
	case *e == '\x1b':
		switch r {
		case '[':
			*e = '['
		case ']', 'P', '^', '_', 'X':
			*e = ']'
		default:
			// Stay in ESC state across ECMA-48 intermediate bytes (e.g. ESC ( B).
			if r < 0x20 || r > 0x2f {
				*e = 0
			}
		}
	case *e == ']':
		if r == '\a' || r == '\u009c' {
			*e = 0
		}
	case *e == '[':
		if r >= 0x40 && r <= 0x7e {
			*e = 0
		}
	case r == '\u009b':
		*e = '['
	case r == '\u009d':
		*e = ']'
	default:
		return (r < ' ' && r != '\t') || (r >= 0x7f && r <= 0x9f)
	}
	return true
}

const (
	maskNone byte = iota
	maskStart
	maskWord
	maskLine
	// Quoted or bracketed values store their closing delimiter ('"', '\'', ']').
)

type logSanitizer struct {
	out    *bufio.Writer
	err    error
	column int

	pem       bool
	pemLines  int
	fragment  bool
	indent    int
	env       bool
	mask      byte
	maskLines int
	header    bool
	escaped   bool
	keyIndent int
	continued bool
}

func (s *logSanitizer) emit(p []byte) {
	if s.err != nil || len(p) == 0 {
		return
	}
	for len(p) > maxLogLineBytes-s.column {
		n := maxLogLineBytes - s.column
		for n > 0 && !utf8.RuneStart(p[n]) {
			n--
		}
		if n == 0 && s.column == 0 {
			// Defensive guard: input is valid UTF-8 and maxLogLineBytes >= 4,
			// so this branch is unreachable in normal operation.
			n = min(len(p), maxLogLineBytes)
		}
		if n > 0 {
			if _, err := s.out.Write(p[:n]); err != nil {
				s.err = err
				return
			}
		}
		if err := s.out.WriteByte('\n'); err != nil {
			s.err = err
			return
		}
		s.column = 0
		p = p[n:]
	}
	if len(p) != 0 {
		if _, err := s.out.Write(p); err != nil {
			s.err = err
			return
		}
		s.column += len(p)
	}
}

func (s *logSanitizer) resetMask() {
	s.mask = maskNone
	s.maskLines = 0
	s.header = false
	s.escaped = false
}

func (s *logSanitizer) beginLine(line []byte) int {
	trimmed := bytes.TrimLeft(line, " \t")
	s.indent = len(line) - len(trimmed)
	if len(trimmed) == 0 {
		return 0
	}

	if s.pem {
		s.pemLines++
		if s.pemLines <= maxPEMLines && looksLikePEMLine(trimmed) {
			return 0
		}
		// Unterminated PEM block: recover before suppressing subsequent logs.
		s.pem = false
		s.pemLines = 0
		if s.column > 0 {
			if err := s.out.WriteByte('\n'); err != nil {
				s.err = err
				return 0
			}
			s.column = 0
		}
	}

	if s.mask != maskNone {
		s.maskLines++
		if s.maskLines <= maxMultilineValueLines && (s.continued || s.indent > s.keyIndent) {
			if s.mask == maskWord || s.mask == maskStart {
				s.mask = maskLine
			}
		} else {
			s.resetMask()
		}
	}

	if s.env {
		s.env = false
		if key := envValuePattern.Find(line); key != nil {
			s.emit(key)
			s.emit(redactionMarker)
			s.mask = maskStart
			s.maskLines = 0
			s.header = false
			s.escaped = false
			s.keyIndent = s.indent
			return len(key)
		}
	}

	if s.mask == maskNone {
		switch trimmed[0] {
		case '-', 'n', 'N', '"', '\'':
			s.env = envNamePattern.Match(trimmed)
		}
	}
	return 0
}

// filter processes a complete normalized line (final == true) or the safe
// prefix of an oversized line (final == false), returning the number of bytes
// consumed from line.
func (s *logSanitizer) filter(line []byte, final bool) int {
	end := len(line)
	if !final {
		end -= redactionLookahead
		for end > 0 && !utf8.RuneStart(line[end]) {
			end--
		}
	}

	i := 0
	if !s.fragment {
		i = s.beginLine(line)
	}
	s.fragment = !final
	s.continued = final && len(line) != 0 && line[len(line)-1] == '\\'

	start := i
	for i < end {
		if s.pem {
			n := bytes.Index(line[i:], pemEndPrefix)
			if n == -1 || i+n >= end {
				return end
			}
			i += n
			if m := privateKeyEndPattern.Find(line[i:]); m != nil {
				s.pem = false
				s.pemLines = 0
				i += len(m)
			} else {
				i++
			}
			start = i
			continue
		}

		b := line[i]
		// Check for PEM headers even inside another redaction, because a PEM
		// block can span lines past the end of the enclosing credential value.
		if b == '-' && bytes.HasPrefix(line[i:], pemBeginPrefix) && privateKeyStartPattern.Match(line[i:]) {
			switch s.mask {
			case maskNone:
				s.emit(line[start:i])
				s.emit(redactionMarker)
			case maskStart:
				s.resetMask()
			}
			s.pem = true
			s.pemLines = 0
			i += len(pemBeginPrefix)
			start = i
			continue
		}

		if s.mask != maskNone {
			if n := s.skipValue(line[i:]); n != 0 {
				i += n
				start = i
				continue
			}
		} else if credFirstByte[b] {
			if key := matchCredentialPrefix(line, i); key != nil {
				i += len(key)
				s.emit(line[start:i])
				s.emit(redactionMarker)
				start = i
				s.mask = maskStart
				s.maskLines = 0
				s.escaped = false
				// Authorization headers may use custom schemes with spaces/commas.
				s.header = (b|0x20 == 'a') && (line[i-len(key)+1]|0x20 == 'u')
				s.keyIndent = s.indent
				continue
			}
		}
		i++
	}

	s.emit(line[start:i])
	return i
}

// looksLikePEMLine reports whether trimmed can plausibly belong to the body,
// armor headers, or closing delimiter of a PEM private key block.
func looksLikePEMLine(trimmed []byte) bool {
	if bytes.HasPrefix(trimmed, pemEndPrefix) {
		return true
	}
	for _, hdr := range []string{"Proc-Type:", "DEK-Info:", "Version:", "Comment:", "Hash:"} {
		if bytes.HasPrefix(trimmed, []byte(hdr)) {
			return true
		}
	}
	for _, b := range trimmed {
		switch {
		case (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9'):
		case b == '+' || b == '/' || b == '=' || b == ' ' || b == '\t':
		default:
			return false
		}
	}
	return true
}

func isASCIIIdent(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func hasPrefixFold4(p []byte, a, b, c, d byte) bool {
	return len(p) >= 4 &&
		(p[0]|0x20) == a &&
		(p[1]|0x20) == b &&
		(p[2]|0x20) == c &&
		(p[3]|0x20) == d
}

// matchCredentialPrefix checks exact 4-byte ASCII prefixes before invoking
// credentialKeyPattern so ordinary logs avoid regex evaluation.
func matchCredentialPrefix(line []byte, i int) []byte {
	p := line[i:]
	if len(p) < 6 {
		return nil
	}
	switch p[0] | 0x20 {
	case 'a':
		if hasPrefixFold4(p, 'a', 'u', 't', 'h') ||
			(len(p) >= 4 && (p[1]|0x20) == 'w' && (p[2]|0x20) == 's' && (p[3] == '_' || p[3] == '-' || (p[3]|0x20) == 's')) {
			return credentialKeyPattern.Find(p)
		}
	case 'b':
		if (i == 0 || !isASCIIIdent(line[i-1])) && hasPrefixFold4(p, 'b', 'e', 'a', 'r') {
			return credentialKeyPattern.Find(p)
		}
	case 'c':
		if hasPrefixFold4(p, 'c', 'l', 'i', 'e') {
			return credentialKeyPattern.Find(p)
		}
	case 's':
		if hasPrefixFold4(p, 's', 'e', 'c', 'r') {
			return credentialKeyPattern.Find(p)
		}
	case 't':
		if hasPrefixFold4(p, 't', 'o', 'k', 'e') {
			return credentialKeyPattern.Find(p)
		}
	case '-':
		if p[1] == '-' && (hasPrefixFold4(p[2:], 't', 'o', 'k', 'e') ||
			hasPrefixFold4(p[2:], 'c', 'l', 'i', 'e') ||
			hasPrefixFold4(p[2:], 'a', 'w', 's', '-')) {
			return credentialKeyPattern.Find(p)
		}
	}
	return nil
}

func (s *logSanitizer) skipValue(p []byte) int {
	c := p[0]
	switch s.mask {
	case maskStart:
		if c == ' ' || c == '\t' || (c == '\\' && len(p) == 1) {
			return 1
		}
		s.escaped = c == '\\' && (p[1] == '"' || p[1] == '\'')
		switch {
		case s.escaped:
			s.mask = p[1]
			return 2
		case c == '"' || c == '\'':
			s.mask = c
		case c == '[':
			s.mask = ']'
		default:
			if scheme := authSchemePattern.Find(p); scheme != nil && (s.header || len(scheme) < len(p)) {
				s.header = false
				return len(scheme)
			}
			s.mask = maskWord
			if s.header {
				// Digest and signed requests can contain spaces and commas.
				s.mask = maskLine
			}
		}
	case maskWord:
		switch c {
		case ' ', '\t', ',', ';', '"', '\'', ']', '}', '&':
			s.resetMask()
			return 0
		}
	case '"', '\'', ']':
		if c == '\\' && len(p) > 1 {
			if s.escaped && p[1] == s.mask {
				s.resetMask()
			}
			return 2
		}
		if c == s.mask {
			s.resetMask()
		}
	}
	return 1
}
