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
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSanitizeWriter(t *testing.T) {
	t.Run("strips ANSI CSI OSC NUL and resolves CR overwrites", func(t *testing.T) {
		input := "\x1b[31mERROR\x1b[0m \x1b]0;window title\x07progress 10%\rprogress 100%\r\nok\x00done\n"
		got := string(SanitizeBytes([]byte(input)))
		want := "progress 100%\nokdone\n"
		if got != want {
			t.Errorf("SanitizeBytes() = %q, want %q", got, want)
		}
	})

	t.Run("repairs invalid UTF-8 and preserves valid UTF-8 across chunk splits", func(t *testing.T) {
		var out bytes.Buffer
		sw := NewSanitizeWriter(&out)
		// Split 3-byte UTF-8 rune "€" (0xE2 0x82 0xAC) across two Write calls plus invalid bytes.
		_, _ = sw.Write([]byte("price: \xe2\x82"))
		_, _ = sw.Write([]byte("\xac bad:\xff\xfe!\n"))
		if err := sw.Flush(); err != nil {
			t.Fatalf("Flush: %v", err)
		}
		got := out.String()
		if !utf8.ValidString(got) {
			t.Fatalf("output is not valid UTF-8: %q", got)
		}
		if !strings.Contains(got, "price: €") {
			t.Errorf("valid split UTF-8 rune was corrupted: %q", got)
		}
		if !strings.Contains(got, "\uFFFD") {
			t.Errorf("invalid UTF-8 bytes should become replacement rune: %q", got)
		}
	})

	t.Run("redacts PEM private keys and Bearer/Basic tokens", func(t *testing.T) {
		input := strings.Join([]string{
			"normal line",
			"Authorization: Bearer eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.SECRET_PAYLOAD_VALUE.SIG",
			"Authorization: Basic dXNlcjpzdXBlcnNlY3JldHBhc3N3b3Jk",
			"AWS_SECRET_ACCESS_KEY=wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
			"client-key-data: LS0tLS1CRUdJTiBSU0EgUFJJVkFURSBLRVktLS0tLQ==",
			"-----BEGIN RSA PRIVATE KEY-----",
			"MIIEpAIBAAKCAQEA0Z3VS5JJcds3xfn/ygWyF8PbnGy0AHB7MhgwN1j",
			"-----END RSA PRIVATE KEY-----",
			"after key",
		}, "\n") + "\n"

		got := string(SanitizeBytes([]byte(input)))
		for _, secret := range []string{
			"SECRET_PAYLOAD_VALUE",
			"dXNlcjpzdXBlcnNlY3JldHBhc3N3b3Jk",
			"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
			"LS0tLS1CRUdJTiBSU0EgUFJJVkFURSBLRVktLS0tLQ==",
			"MIIEpAIBAAKCAQEA0Z3VS5JJcds3xfn",
		} {
			if strings.Contains(got, secret) {
				t.Errorf("sanitized output leaked secret %q:\n%s", secret, got)
			}
		}
		if !strings.Contains(got, "[REDACTED PRIVATE KEY]") {
			t.Errorf("missing private key redaction marker:\n%s", got)
		}
		if !strings.Contains(got, "normal line") || !strings.Contains(got, "after key") {
			t.Errorf("surrounding diagnostic lines were lost:\n%s", got)
		}
	})

	t.Run("wraps ultra-long lines at UTF-8 rune boundaries", func(t *testing.T) {
		longLine := strings.Repeat("é", 5000) + "\n" // 10,000 bytes, 2-byte UTF-8 runes
		got := SanitizeBytes([]byte(longLine))
		if !utf8.Valid(got) {
			t.Fatalf("wrapped output is not valid UTF-8")
		}
		for _, line := range bytes.Split(got, []byte{'\n'}) {
			if len(line) > maxSanitizedLineBytes {
				t.Errorf("line length %d exceeds maxSanitizedLineBytes %d", len(line), maxSanitizedLineBytes)
			}
		}
		// Verify lossless wrapping (excluding inserted newlines).
		if stripped := strings.ReplaceAll(string(got), "\n", ""); stripped != strings.Repeat("é", 5000) {
			t.Errorf("wrapped content length = %d, want %d", len(stripped), 10000)
		}
	})

	t.Run("lazySanitizedFile skips creating empty files and Abort removes partial", func(t *testing.T) {
		dir := t.TempDir()
		emptyPath := filepath.Join(dir, "empty.log")
		var lf lazySanitizedFile
		lf.Reset(emptyPath, 0o600, nil)
		_, _ = lf.WriteRaw([]byte("\x00\x1b[31m\x1b[0m"))
		if err := lf.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if _, err := os.Stat(emptyPath); !os.IsNotExist(err) {
			t.Errorf("expected no file for empty sanitized output, stat err = %v", err)
		}

		abortPath := filepath.Join(dir, "partial.log")
		lf.Reset(abortPath, 0o600, nil)
		_, _ = lf.WriteRaw([]byte("partial line\n"))
		lf.Abort()
		if _, err := os.Stat(abortPath); !os.IsNotExist(err) {
			t.Errorf("expected Abort to delete partial file, stat err = %v", err)
		}
	})

	t.Run("unmatched PEM header in log error does not swallow subsequent lines", func(t *testing.T) {
		var in bytes.Buffer
		in.WriteString("line before\n")
		in.WriteString(`E0101 loader.go:1] cannot parse key, got "-----BEGIN RSA PRIVATE KEY-----" header only` + "\n")
		for range 200 {
			in.WriteString("Jan 1 00:00:00 host kubelet[1]: important diagnostic line\n")
		}
		got := string(SanitizeBytes(in.Bytes()))
		if strings.Count(got, "important diagnostic line") != 200 {
			t.Errorf("expected all 200 subsequent lines preserved, got %d", strings.Count(got, "important diagnostic line"))
		}
	})

	t.Run("redacts journald-prefixed PEM private key body without dropping trailing logs", func(t *testing.T) {
		input := strings.Join([]string{
			"Jan 01 12:00:00 node cloud-init[123]: before key",
			"Jan 01 12:00:00 node cloud-init[123]: -----BEGIN RSA PRIVATE KEY-----",
			"Jan 01 12:00:00 node cloud-init[123]: MIIEpAIBAAKCAQEA0Z3VS5JJcds3xfn/ygWyF8PbnGy0AHB7MhgwN1j",
			"Jan 01 12:00:00 node cloud-init[123]: AQAB==",
			"Jan 01 12:00:00 node cloud-init[123]: -----END RSA PRIVATE KEY-----",
			"Jan 01 12:00:01 node cloud-init[123]: after key ok",
		}, "\n") + "\n"
		got := string(SanitizeBytes([]byte(input)))
		if strings.Contains(got, "MIIEpAIBAAKCAQEA0Z3VS5JJcds3xfn") || strings.Contains(got, "AQAB==") {
			t.Errorf("prefixed PEM key body leaked:\n%s", got)
		}
		if !strings.Contains(got, "before key") || !strings.Contains(got, "after key ok") {
			t.Errorf("surrounding journal lines lost:\n%s", got)
		}
	})
}
