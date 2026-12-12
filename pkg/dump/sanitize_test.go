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
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"unicode/utf8"
)

func TestSanitizeStream(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "empty", input: "", want: ""},
		{name: "plain", input: "pod\tready\n\n東京", want: "pod\tready\n\n東京"},
		{name: "controls", input: "a\x00\a\b\f\v\x7f\u0085b\tc", want: "ab\tc"},
		{name: "CSI", input: "\x1b[?25l\x1b[31mred\x1b[0m\u009b2K!", want: "red!"},
		{name: "8-bit ANSI", input: "\x9b31mred\x9b0m\x9d0;title\x9c!", want: "red!"},
		{name: "charset ESC", input: "\x1b(Bhello\x1b=world", want: "helloworld"},
		{name: "OSC", input: "\x1b]0;title\a\x1b]8;;https://example.test\x1b\\link\x1b]8;;\x1b\\", want: "link"},
		{name: "truncated escape", input: "first\x1b]ignored\nnext\x1b[32", want: "first\nnext"},
		{name: "progress", input: "1%\r40%\r\x1b[Kdone\r\nnext\r", want: "done\nnext"},
		{name: "malformed UTF-8", input: "a\xffb\n\xc3", want: "a\ufffdb\n\ufffd"},
		{name: "header", input: "forbidden: Authorization: Bearer sensitive\nnext", want: "forbidden: Authorization: [REDACTED]\nnext"},
		{name: "JSON", input: `{"AUTHORIZATION":"Basic sensitive==","port":80}`, want: `{"AUTHORIZATION":[REDACTED],"port":80}`},
		{name: "shell", input: `export AWS_SECRET_ACCESS_KEY='foo + bar' region=us`, want: `export AWS_SECRET_ACCESS_KEY=[REDACTED] region=us`},
		{name: "kubeconfig", input: "client-key-data: c2VjcmV0==\nserver: example", want: "client-key-data: [REDACTED]\nserver: example"},
		{name: "shorthand", input: "token: secret\nBearer abc.def.ghi", want: "token: [REDACTED]\nBearer [REDACTED]"},
		{name: "multiple", input: `aws_secret_access_key=abc/def+ghi==, clientKeyData="secret"; done`, want: `aws_secret_access_key=[REDACTED], clientKeyData=[REDACTED]; done`},
		{name: "decorated", input: "AWS_\x1b[1mSECRET\x00_ACCESS_KEY=abc\x1b[0m", want: "AWS_SECRET_ACCESS_KEY=[REDACTED]"},
		{
			name:  "public material",
			input: "-----BEGIN CERTIFICATE-----\ncert\n-----END CERTIFICATE-----\nclient-certificate-data: public",
			want:  "-----BEGIN CERTIFICATE-----\ncert\n-----END CERTIFICATE-----\nclient-certificate-data: public",
		},
		{name: "escaped JSON", input: `msg="{\"authorization\":\"Bearer hidden\",\"status\":403}"`, want: `msg="{\"authorization\":[REDACTED],\"status\":403}"`},
		{name: "already masked", input: "token: [REDACTED]", want: "token: [REDACTED]"},
		{name: "unrelated", input: "authorization failed: token expired; AWS_ACCESS_KEY_ID=test; cupbearer foo", want: "authorization failed: token expired; AWS_ACCESS_KEY_ID=test; cupbearer foo"},
		{name: "unterminated quote recovers on next line", input: "token: \"unterminated\n2026-12-12 kubelet: healthy", want: "token: [REDACTED]\n2026-12-12 kubelet: healthy"},
		{name: "empty YAML key does not redact next sibling key", input: "client-key-data:\nserver: https://example.com", want: "client-key-data:[REDACTED]\nserver: https://example.com"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := sanitizeText(tc.input); got != tc.want {
				t.Errorf("sanitizeText() = %q, want %q", got, tc.want)
			}
			var out strings.Builder
			if err := sanitizeStream(&out, iotest.OneByteReader(strings.NewReader(tc.input))); err != nil {
				t.Fatalf("sanitizeStream(OneByteReader) unexpected error: %v", err)
			}
			if got := out.String(); got != tc.want {
				t.Errorf("sanitizeStream(OneByteReader) = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSanitizePrivateKeys(t *testing.T) {
	kinds := []string{
		"PRIVATE KEY",
		"RSA PRIVATE KEY",
		"EC PRIVATE KEY",
		"OPENSSH PRIVATE KEY",
		"ENCRYPTED PRIVATE KEY",
		"PGP PRIVATE KEY BLOCK",
	}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			start := "-----BEGIN " + kind + "-----"
			end := "-----END " + kind + "-----"
			in := "before " + start + "\r\nsensitive\n" + end + " after\n" + start + `\nsensitive\n` + end

			var out strings.Builder
			if err := sanitizeStream(&out, iotest.OneByteReader(strings.NewReader(in))); err != nil {
				t.Fatalf("sanitizeStream() unexpected error: %v", err)
			}
			const want = "before [REDACTED] after\n[REDACTED]"
			if got := out.String(); got != want {
				t.Errorf("sanitizeStream() = %q, want %q", got, want)
			}
		})
	}

	const key = "-----BEGIN PRIVATE KEY-----hidden-----END PRIVATE KEY-----"
	if got, want := sanitizeText(key+key), "[REDACTED][REDACTED]"; got != want {
		t.Errorf("sanitizeText(adjacent keys) = %q, want %q", got, want)
	}
	if got, want := sanitizeText("safe\n-----BEGIN PRIVATE KEY-----\ntruncated"), "safe\n[REDACTED]"; got != want {
		t.Errorf("sanitizeText(unterminated PEM body) = %q, want %q", got, want)
	}

	// An unterminated PEM block followed by ordinary timestamped logs must
	// recover rather than suppressing the rest of the log file.
	unterminated := "safe\n-----BEGIN PRIVATE KEY-----\nMIIEvQIBADAN\n2026-12-12T00:00:00Z kubelet: pod started"
	wantRecovered := "safe\n[REDACTED]\n2026-12-12T00:00:00Z kubelet: pod started"
	if got := sanitizeText(unterminated); got != wantRecovered {
		t.Errorf("sanitizeText(unterminated PEM before log) = %q, want %q", got, wantRecovered)
	}
}

func TestSanitizeCredentialContinuations(t *testing.T) {
	inputs := []string{
		`Authorization: Digest username="hidden", signature="hidden"`,
		"Authorization: Bearer\n\thidden",
		"Authorization: Bearer hidden\n  hidden",
		"Authorization: [Bearer hidden]",
		"--token hidden",
		"AWS_SECRET_ACCESS_KEY=hidden\\\nhidden",
		`{"name":"AWS_SECRET_ACCESS_KEY","value":"hidden"}`,
		"- name: AWS_SECRET_ACCESS_KEY\n  value: hidden",
		"- name: AUTHORIZATION_TOKEN\n  value: Bearer hidden",
		"client-key-data: |-\n   hidden\n   hidden",
		"  client-key-data: >\n    hidden\n    hidden",
		"client-key-data:\n   hidden",
		"client-key-data: -----BEGIN PRIVATE KEY-----\nhidden\n-----END PRIVATE KEY-----",
		"client-key-data: \"hidden\n  hidden\"",
	}
	for _, in := range inputs {
		got := sanitizeText(in + "\nnext: safe")
		if strings.Contains(got, "hidden") {
			t.Errorf("sanitizeText(%q) leaked value: %q", in, got)
		}
		if !strings.Contains(got, "[REDACTED]") {
			t.Errorf("sanitizeText(%q) missing marker: %q", in, got)
		}
		if !strings.HasSuffix(got, "next: safe") {
			t.Errorf("sanitizeText(%q) suppressed trailing line: %q", in, got)
		}
	}
}

func TestSanitizeAcrossFragments(t *testing.T) {
	large := strings.Repeat("sensitive", 2000)
	patterns := []struct {
		start string
		end   string
	}{
		{start: "AWS_SECRET_ACCESS_KEY="},
		{start: `"client-key-data":"`, end: `"`},
		{start: "Authorization: Bearer "},
		{start: "-----BEGIN OPENSSH PRIVATE KEY-----", end: "-----END OPENSSH PRIVATE KEY-----"},
	}

	for _, tc := range patterns {
		for offset := range len(tc.start) + 1 {
			prefix := strings.Repeat("x", maxLogLineBytes-offset)
			got := sanitizeText(prefix + tc.start + large + tc.end + "\nsafe")
			unwrapped := strings.ReplaceAll(got, "\n", "")
			if !strings.HasPrefix(unwrapped, prefix) ||
				strings.Contains(unwrapped, "sensitive") ||
				!strings.HasSuffix(unwrapped, "[REDACTED]safe") {
				t.Fatalf("secret %q split at byte %d not safely replaced", tc.start, offset)
			}
		}
	}

	const start = "-----BEGIN RSA PRIVATE KEY-----"
	in := start + strings.Repeat("x", maxLogLineBytes-len(start)-2) + "-----END RSA PRIVATE KEY-----safe"
	if got, want := sanitizeText(in), "[REDACTED]safe"; got != want {
		t.Fatalf("sanitizeText(split closing PEM) = %q, want %q", got, want)
	}
}

func TestSanitizeLongLines(t *testing.T) {
	in := strings.Repeat("x", 4095) + strings.Repeat("本𝄞", 150000) + "\n" + strings.Repeat("x", 4096) + "\nend"
	got := sanitizeText(in)
	if !utf8.ValidString(got) {
		t.Fatal("sanitizeText() produced invalid UTF-8")
	}
	if !strings.HasPrefix(got, in[:4095]+"\n本") || !strings.HasSuffix(got, in[len(in)-4101:]) {
		t.Fatal("sanitizeText() wrapped at wrong rune boundary or added extra newline")
	}
	for line := range strings.SplitSeq(got, "\n") {
		if len(line) > maxLogLineBytes {
			t.Fatalf("wrapped line length = %d, want <= %d", len(line), maxLogLineBytes)
		}
	}
	if strings.ReplaceAll(got, "\n", "") != strings.ReplaceAll(in, "\n", "") {
		t.Fatal("sanitizeText() corrupted content while wrapping")
	}

	// Verify a 4-byte rune that does not fit in the remaining 2 bytes wraps
	// cleanly onto the next line without splitting or looping.
	boundary := strings.Repeat("x", 4094) + "𝄞"
	wantBoundary := strings.Repeat("x", 4094) + "\n𝄞"
	if got := sanitizeText(boundary); got != wantBoundary {
		t.Errorf("sanitizeText(4094 + 4-byte rune) len=%d, want %d", len(got), len(wantBoundary))
	}
}

func TestSanitizeStreamErrors(t *testing.T) {
	interrupted := errors.New("transport interrupted")
	var out strings.Builder
	in := io.MultiReader(strings.NewReader("ready\nAuthorization: Bearer hidden"), iotest.ErrReader(interrupted))
	if err := sanitizeStream(&out, in); !errors.Is(err, interrupted) {
		t.Fatalf("sanitizeStream() err = %v, want %v", err, interrupted)
	}
	if got, want := out.String(), "ready\nAuthorization: [REDACTED]"; got != want {
		t.Fatalf("sanitizeStream() partial output = %q, want %q", got, want)
	}

	for _, n := range []int{1, 20000} {
		err := sanitizeStream(shortLogWriter{}, strings.NewReader(strings.Repeat("x", n)))
		if !errors.Is(err, io.ErrShortWrite) {
			t.Errorf("sanitizeStream(%d bytes) err = %v, want %v", n, err, io.ErrShortWrite)
		}
	}
}

type shortLogWriter struct{}

func (shortLogWriter) Write(p []byte) (int, error) { return len(p) / 2, nil }

func BenchmarkSanitizeStream(b *testing.B) {
	cases := []struct {
		name  string
		input string
	}{
		{
			name:  "journal",
			input: strings.Repeat("Dec 04 01:23:34 node kubelet[420]: I1204 01:23:34.120421 reconciler.go:201] MountVolume succeeded for volume \"kube-api-access\" pod=\"kube-system/dns\"\n", 1024),
		},
		{
			name:  "credentials",
			input: strings.Repeat("\x1b[31merror\x1b[0m: Authorization: Bearer hidden\nclient-key-data: abc==\n", 1024),
		},
		{
			name:  "long",
			input: strings.Repeat("a", 1<<20),
		},
	}

	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(tc.input)))
			b.ReportAllocs()
			var in strings.Reader
			for b.Loop() {
				in.Reset(tc.input)
				if err := sanitizeStream(io.Discard, &in); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
