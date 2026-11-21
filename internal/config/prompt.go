package config

import (
	"compress/gzip"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

const gzipPromptPrefix = "gzip+base64:"
const maxDecodedSystemPromptBytes = 192 * 1024

func loadSystemPrompt(value string) (string, error) {
	invalid := errors.New("invalid SYSTEM_PROMPT")
	if len(value) > MaxSystemPromptBytes {
		return "", invalid
	}
	if encoded, ok := strings.CutPrefix(value, gzipPromptPrefix); ok {
		reader, err := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(encoded)))
		if err != nil {
			return "", invalid
		}
		defer reader.Close()
		decoded, err := io.ReadAll(io.LimitReader(reader, maxDecodedSystemPromptBytes+1))
		if err != nil || len(decoded) > maxDecodedSystemPromptBytes || !utf8.Valid(decoded) {
			return "", invalid
		}
		value = string(decoded)
	}
	if strings.TrimSpace(value) == "" || strings.ContainsRune(value, '\x00') {
		return "", invalid
	}
	return value, nil
}
