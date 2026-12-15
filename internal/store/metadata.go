package store

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Task metadata is caller-owned: the core bounds and screens it but never
// reads meaning from a key or value. Bounds match resource metadata.
const (
	metadataMaxEntries = 64
	metadataMaxKey     = 256
	metadataMaxValue   = 4096
)

// The screen is a best-effort guard against pasting a credential into a fact,
// not a secret scanner: it knows credential-shaped names and well-known
// token formats only.
var (
	credentialKeySuffixes = []string{"token", "secret", "password", "passwd", "credential", "credentials", "authorization", "cookie"}
	credentialKeyParts    = []string{"apikey", "privatekey", "accesskey", "secretkey"}
	credentialText        = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY` +
		`|\b(gh[pousr]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{16,}|sk-[A-Za-z0-9_-]{16,}|xai-[A-Za-z0-9]{16,}|xox[abprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}|AIza[0-9A-Za-z_-]{30,}|eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})` +
		`|(?i:\bbearer\s+[A-Za-z0-9._~+/=-]{16,})` +
		`|(?i:(password|passwd|secret|token|api[_-]?key)=\S{4,})` +
		`|[A-Za-z][A-Za-z0-9+.-]*://[^/\s@]+:[^/\s@]+@`)
)

// ValidateTaskMetadata checks facts a caller is about to write. Errors never
// repeat the rejected key or value, which may be the credential itself.
func ValidateTaskMetadata(metadata map[string]string) error {
	if err := validateMetadataShape(metadata); err != nil {
		return err
	}
	for key, value := range metadata {
		if credentialKey(key) || credentialText.MatchString(key) || credentialText.MatchString(value) {
			return newError(KindUsage, "Task metadata looks like it holds a credential", "Record a non-secret fact; keep credential values out of akagent")
		}
	}
	return nil
}

// validateMetadataShape is also applied on read. The credential screen is not,
// so tightening it later cannot make an existing record unreadable.
func validateMetadataShape(metadata map[string]string) error {
	if len(metadata) > metadataMaxEntries {
		return newError(KindUsage, "Task metadata has too many entries", "Keep at most 64 metadata entries on a task")
	}
	for key, value := range metadata {
		if strings.TrimSpace(key) == "" || len(key) > metadataMaxKey || len(value) > metadataMaxValue || !singleLine(key) || !singleLine(value) {
			return newError(KindUsage, "Task metadata keys and values must be bounded single lines", "Retry with bounded non-secret metadata")
		}
	}
	return nil
}

// singleLine also rejects other control characters and invalid UTF-8, which
// would leave a stored task that TOON output cannot represent faithfully.
func singleLine(value string) bool {
	return utf8.ValidString(value) && strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsControl(r) || r == '\u2028' || r == '\u2029'
	}) < 0
}

func credentialKey(key string) bool {
	lower := strings.ToLower(key)
	segments := strings.FieldsFunc(lower, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for _, segment := range segments {
		for _, suffix := range credentialKeySuffixes {
			if strings.HasSuffix(segment, suffix) {
				return true
			}
		}
	}
	joined := strings.Join(segments, "")
	for _, part := range credentialKeyParts {
		if strings.Contains(joined, part) {
			return true
		}
	}
	return false
}
