package proxy

import (
	"encoding/base64"
	"encoding/json"
	"strings"
)

// perMessageOverhead accounts for role markers, delimiters, and structural
// tokens that the API adds per message (~4 tokens).
const perMessageOverhead = 4

// Non-text blocks are charged a fixed allowance instead of being tokenized. A
// Base64 payload is roughly one token per character to a text tokenizer and at
// most a few thousand tokens to the API, so counting the encoding made a single
// 300k-character screenshot a 75k-token message: twelve messages came out at
// 830k while the API charged 67k for them, and the collapse walked down to
// those twelve messages instead of filling the floor (2026-11-16,
// ses_e35dab10effeNXZWn1BcP167oy).
//
// Sources: vision docs "Resolution and token cost" (an image costs
// ceil(w/28)*ceil(h/28) visual tokens, capped at 1.568 on the standard tier and
// 4.784 on the high-resolution tier) and pdf-support "Estimate your costs" (a
// page costs 1.500-3.000 text tokens plus its page image).
const (
	// imageTokenCost is the standard-tier cap for one image. The
	// high-resolution tier can charge up to 4.784; undervaluing one image costs
	// a bounded fraction of the floor, while the overcount it replaces was 12x.
	imageTokenCost = 1600
	// documentPageTokenCost is one PDF page: text at the documented upper bound
	// plus its page image at the standard-tier cap.
	documentPageTokenCost = 3000 + imageTokenCost
	// assumedDocumentPages: the page count is not derivable from a document
	// block, so a document is charged as this many pages. A one-page invoice is
	// overcounted and a 100-page report undercounted, both bounded.
	assumedDocumentPages = 5
	documentTokenCost    = documentPageTokenCost * assumedDocumentPages
	// opaqueBlockTokenCost covers an encoded blob whose content we cannot size
	// at all (redacted_thinking carries encrypted reasoning). The value is a
	// deliberate mid-range bound: the block is neither free nor charged by its
	// encrypted length.
	opaqueBlockTokenCost = 1000
	// payloadStringLimit is the length above which a string inside a block of
	// unknown shape counts as a payload rather than prose.
	payloadStringLimit = 4096
	// maxDecodedDocument bounds decoding for a count of a Base64 text document,
	// compared against its encoded length; above it the arithmetic stands in.
	maxDecodedDocument = 1 << 20
)

// countContentTokens estimates tokens by extracting actual text content from
// messages instead of tokenizing the JSON wire format. Text and structure are
// counted as they arrive, encoded payloads by their documented allowance; the
// figure it replaces ("JSON inflates counts 10-100x") was measured as a 2.6 %
// overestimate, while pure text extraction undercounts tool-heavy histories.
func countContentTokens(messages []any, tokenize func(string) int) int {
	total := 0
	for _, msg := range messages {
		m, ok := msg.(map[string]any)
		if !ok {
			continue
		}
		total += perMessageOverhead
		total += extractContentTokens(m["content"], tokenize)
		// Responses passthrough markers carry their payload outside content
		// (reasoning/compaction state). Counting only the overhead would make
		// arbitrarily large items invisible to every collapse/stub threshold.
		if raw, ok := m["_responses_passthrough"]; ok {
			if data, err := json.Marshal(raw); err == nil {
				total += tokenize(string(data))
			}
		}
	}
	return total
}

// estimateMessageContentTokens estimates tokens for a single message
// using content extraction instead of JSON marshaling.
func estimateMessageContentTokens(msg map[string]any, tokenize func(string) int) int {
	return perMessageOverhead + extractContentTokens(msg["content"], tokenize)
}

// extractContentTokens recursively extracts and tokenizes text content
// from a message's content field. Handles both string content and
// content block arrays (text, thinking, tool_use, tool_result).
func extractContentTokens(content any, tokenize func(string) int) int {
	switch c := content.(type) {
	case string:
		return tokenize(c)

	case []any:
		total := 0
		for _, block := range c {
			b, ok := block.(map[string]any)
			if !ok {
				continue
			}
			blockType, _ := b["type"].(string)

			switch blockType {
			case "text":
				if text, ok := b["text"].(string); ok {
					total += tokenize(text)
				}

			case "thinking":
				// API uses "thinking" key, but some test data uses "text"
				if text, ok := b["thinking"].(string); ok {
					total += tokenize(text)
				} else if text, ok := b["text"].(string); ok {
					total += tokenize(text)
				}

			case "tool_use":
				// Count tool name + serialized input
				if name, ok := b["name"].(string); ok {
					total += tokenize(name)
				}
				if input, ok := b["input"]; ok {
					data, err := json.Marshal(input)
					if err == nil {
						total += tokenize(string(data))
					}
				}

			case "tool_result":
				// tool_result content can be string or nested blocks
				if nested, ok := b["content"]; ok {
					total += extractContentTokens(nested, tokenize)
				}
				// Also count tool_use_id (small but present)
				if id, ok := b["tool_use_id"].(string); ok {
					total += tokenize(id)
				}

			case "image", "image_url":
				// Both shapes reach the estimator: Claude Code sends the Anthropic
				// image block, the OpenAI-compatible path sends image_url with a
				// data: URL (#44688).
				total += imageTokenCost

			case "document":
				total += documentTokens(b, tokenize)

			case "redacted_thinking":
				total += opaqueBlockTokenCost

			default:
				// Unknown block type: keep the fields that describe it, drop its
				// payload. Marshalling the whole block is what charged Base64 data
				// as prose.
				data, err := json.Marshal(stripLargeStrings(b, payloadStringLimit))
				if err == nil {
					total += tokenize(string(data))
				}
			}
		}
		return total

	default:
		return 0
	}
}

// stripLargeStrings replaces every encoded payload with a placeholder. It runs
// only on blocks whose shape we do not know, so the rule has to separate an
// encoding from prose: a long run of Base64-alphabet characters (or a data: URL)
// is a payload, while minified JSON or any text with a separator is content the
// API charges. Keys are covered as well as values.
func stripLargeStrings(v any, limit int) any {
	switch t := v.(type) {
	case string:
		if isEncodedPayload(t, limit) {
			return "[payload]"
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		payloadKey := "[payload]"
		for k, val := range t {
			if isEncodedPayload(k, limit) {
				k = payloadKey
			}
			out[k] = stripLargeStrings(val, limit)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = stripLargeStrings(val, limit)
		}
		return out
	case []string:
		out := make([]any, len(t))
		for i, val := range t {
			out[i] = stripLargeStrings(val, limit)
		}
		return out
	case map[string]string:
		out := make(map[string]any, len(t))
		payloadKey := "[payload]"
		for k, val := range t {
			if isEncodedPayload(k, limit) {
				k = payloadKey
			}
			out[k] = stripLargeStrings(val, limit)
		}
		return out
	default:
		return v
	}
}

// isEncodedPayload reports whether s is a payload rather than prose: long, and
// made only of a Base64 alphabet (standard or url-safe, newlines allowed, as PEM
// and wrapped data: URLs carry them) or prefixed with a data: URL. The bias is
// deliberate and one-sided: a long run of letters, digits and separators without
// any prose separator (a hex dump, a long digit string) is treated as a payload
// and undercounted, while everything with a space or a sentence mark stays text.
func isEncodedPayload(s string, limit int) bool {
	if len(s) <= limit {
		return false
	}
	if strings.HasPrefix(s, "data:") {
		return true
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '+', c == '/', c == '=', c == '-', c == '_', c == '\r', c == '\n':
		default:
			return false
		}
	}
	return true
}

// documentTokens prices a document block. A text document — raw or Base64-encoded
// — is charged as the text the API receives, so its estimate follows the decoded
// length instead of an allowance. Everything else is a page-scan whose page count
// does not follow from the block: bytes per page differ by two orders of magnitude
// between a text page and a scanned one.
func documentTokens(b map[string]any, tokenize func(string) int) int {
	source, ok := b["source"].(map[string]any)
	if !ok {
		return documentTokenCost
	}
	mediaType, _ := source["media_type"].(string)
	if !strings.HasPrefix(mediaType, "text/") {
		return documentTokenCost
	}
	data, _ := source["data"].(string)
	// A url or file_id source carries no bytes we could count, and an empty text
	// source is not free either: fall back to the allowance.
	if data == "" {
		return documentTokenCost
	}
	if source["type"] != "base64" {
		return tokenize(data)
	}
	// Decoding allocates about twice the block on top of the request body. A text
	// document that large is priced from its encoded length instead: Base64 carries
	// 3 bytes per 4 characters, so the decoded size is exact without the copy.
	if len(data) > maxDecodedDocument {
		return int(float64(len(data)) * 0.75 / bytesPerToken)
	}
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		// Not every client encodes with the standard alphabet (url-safe, unpadded):
		// the length still describes the decoded text, so the allowance would be an
		// undercount by up to an order of magnitude.
		return int(float64(len(data)) * 0.75 / bytesPerToken)
	}
	return tokenize(string(raw))
}
