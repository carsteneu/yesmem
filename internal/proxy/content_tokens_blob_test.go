package proxy

import (
	"encoding/base64"
	"strings"
	"testing"
)

// Regression tests for the Sawtooth collapse-to-nothing failure of
// 2026-11-16 (session ses_e35dab10effeNXZWn1BcP167oy, proxy.log req 3530):
// 12 messages were estimated at 830k tokens and the very next request measured
// 67k at the API. The estimator tokenized Base64 image payloads as if they were
// prose, because extractContentTokens handled every block type outside
// text/thinking/tool_use/tool_result by marshalling the whole block to JSON.
//
// Helpers carry the blob prefix so parallel loops in this package cannot
// collide on a name.

const blobCharsPerToken = 4

func estimatorBlobEstimate(text string) int { return len(text) / blobCharsPerToken }

// blobPayload returns a payload of n characters shaped like Base64: fixed
// alphabet, no line breaks. The estimator must never charge its characters as
// tokens, whatever the block type carries it.
func blobPayload(n int) string {
	const alphabet = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"
	b := make([]byte, n)
	for i := range b {
		b[i] = alphabet[i%len(alphabet)]
	}
	return string(b)
}

// blobsUnderTest lists the block shapes a Base64 image or document arrives in.
// Two of them are live: Claude Code sends the Anthropic image block, and the
// OpenAI-compatible path (opencode) sends image_url with a data: URL — the
// proxy translates between them (#44688), so the estimator sees both.
func blobsUnderTest(blob string) map[string]map[string]any {
	return map[string]map[string]any{
		"anthropic_image": {
			"role": "user",
			"content": []any{
				map[string]any{"type": "text", "text": "Screenshot der Konsole"},
				map[string]any{"type": "image", "source": map[string]any{
					"type":       "base64",
					"media_type": "image/png",
					"data":       blob,
				}},
			},
		},
		"openai_image_url": {
			"role": "user",
			"content": []any{
				map[string]any{"type": "text", "text": "Screenshot der Konsole"},
				map[string]any{"type": "image_url", "image_url": map[string]any{
					"url": "data:image/png;base64," + blob,
				}},
			},
		},
		"anthropic_document": {
			"role": "user",
			"content": []any{
				map[string]any{"type": "text", "text": "Rechnung"},
				map[string]any{"type": "document", "source": map[string]any{
					"type":       "base64",
					"media_type": "application/pdf",
					"data":       blob,
				}},
			},
		},
		"redacted_thinking": {
			"role": "assistant",
			"content": []any{
				map[string]any{"type": "redacted_thinking", "data": blob},
			},
		},
		"tool_result_image": {
			"role": "user",
			"content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "toolu_01", "content": []any{
					map[string]any{"type": "image", "source": map[string]any{
						"type":       "base64",
						"media_type": "image/png",
						"data":       blob,
					}},
				}},
			},
		},
	}
}

// TestBlobTokens_PayloadIsNotCountedAsText pins the defect: a 300k-character
// Base64 payload is 75k tokens to a text tokenizer and at most ~1.6k tokens to
// the API. Every image/document block must therefore stay in the low thousands
// no matter how large its payload is.
func TestBlobTokens_PayloadIsNotCountedAsText(t *testing.T) {
	blob := blobPayload(300_000)

	for name, msg := range blobsUnderTest(blob) {
		t.Run(name, func(t *testing.T) {
			got := estimateMessageContentTokens(msg, estimatorBlobEstimate)
			// Room for the block's own allowance plus the surrounding text; the
			// payload's 75.000 text-tokens must not appear here.
			if got > 25_000 {
				t.Fatalf("estimateMessageContentTokens = %d tokens for a %d-character payload, want <= 25000: the Base64 payload is being charged as text", got, len(blob))
			}
			if got <= 0 {
				t.Fatalf("estimateMessageContentTokens = %d, want > 0: the block's own cost disappeared", got)
			}
		})
	}
}

// TestBlobTokens_ImageCostIsStableAcrossPayloadSize pins the second half of the
// rule: the cost of one image must follow the block type, not the encoded
// length. Two payloads that differ 10x in size are two images.
func TestBlobTokens_ImageCostIsStableAcrossPayloadSize(t *testing.T) {
	for name, msg := range blobsUnderTest(blobPayload(100_000)) {
		t.Run(name, func(t *testing.T) {
			small := estimateMessageContentTokens(msg, estimatorBlobEstimate)
			large := estimateMessageContentTokens(blobsUnderTest(blobPayload(1_000_000))[name], estimatorBlobEstimate)
			if small != large {
				t.Fatalf("cost of one %s block = %d for 100k payload but %d for 1M payload, want equal: the estimate still follows the encoded length", name, small, large)
			}
		})
	}
}

// TestBlobTokens_TextIsStillCounted guards the counter-direction: bounding the
// payload must not turn the estimator into "everything is cheap". A future
// block type keeps its structural fields, and real text keeps its full count.
func TestBlobTokens_TextIsStillCounted(t *testing.T) {
	textOnly := map[string]any{
		"role":    "user",
		"content": []any{map[string]any{"type": "text", "text": longString(4000)}},
	}
	// 4000 chars / 4 + 4 overhead
	if got := estimateMessageContentTokens(textOnly, estimatorBlobEstimate); got != 1004 {
		t.Fatalf("text block estimate = %d, want 1004 (4000 chars at 4 chars/token plus overhead)", got)
	}

	// An unknown block type keeps the fields that describe it, even when it
	// carries a payload: the type name must survive the payload redaction.
	unknown := map[string]any{
		"role": "user",
		"content": []any{map[string]any{
			"type":     "container_upload",
			"file_id":  "file_01",
			"filename": "build.log",
			"data":     blobPayload(300_000),
		}},
	}
	got := estimateMessageContentTokens(unknown, estimatorBlobEstimate)
	if got < 5 {
		t.Fatalf("unknown block estimate = %d, want the structural fields counted (type/file_id/filename)", got)
	}
	if got > 25_000 {
		t.Fatalf("unknown block estimate = %d, want <= 25000: the payload leaked into the count", got)
	}
}

// TestBlobCutoff_ScreenshotHistoryKeepsWorkingWindow is the live repro. The
// history is 400 messages with a screenshot every 8th turn — a debugging
// session, exactly the shape that collapsed "3194 -> 12 messages". The walk
// must keep a window that fills the floor, not stop at the last screenshot.
func TestBlobCutoff_ScreenshotHistoryKeepsWorkingWindow(t *testing.T) {
	const (
		n      = 400
		floor  = 50_000
		blobSz = 300_000
	)
	msgs := make([]any, n)
	for i := range msgs {
		role := "user"
		if i%2 == 1 {
			role = "assistant"
		}
		if i%8 == 0 && i > 0 {
			msgs[i] = map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "Screenshot"},
					map[string]any{"type": "image", "source": map[string]any{
						"type":       "base64",
						"media_type": "image/png",
						"data":       blobPayload(blobSz),
					}},
				},
			}
			continue
		}
		msgs[i] = map[string]any{"role": role, "content": longString(1000)}
	}

	cutoff := CalcCollapseCutoff(msgs, 10, floor, estimatorBlobEstimate)
	if cutoff < 0 {
		t.Fatal("CalcCollapseCutoff = -1, want a cutoff: the history is far above the floor")
	}
	if kept := n - cutoff; kept < 100 {
		t.Fatalf("kept %d of %d messages for a %dk floor, want >= 100: one screenshot is being charged as a 75k-token message, so the walk stops at the last image", kept, n, floor/1000)
	}
}

// TestBlobTokens_TextDocumentIsChargedAsText closes the reverse hole the cold
// review found: a document is not always a page-scan. A text/plain document is
// charged by the API as the text it is, in both source encodings, so a paged
// allowance undercounts it in the overflow direction.
func TestBlobTokens_TextDocumentIsChargedAsText(t *testing.T) {
	raw := map[string]any{
		"role": "user",
		"content": []any{map[string]any{"type": "document", "source": map[string]any{
			"type":       "text",
			"media_type": "text/plain",
			"data":       longString(40000),
		}}},
	}
	// 40000 characters at 4 characters per token, plus the message overhead.
	if got := estimateMessageContentTokens(raw, estimatorBlobEstimate); got < 9000 || got > 11000 {
		t.Fatalf("text document estimate = %d, want ~10004: a text/plain document is charged as its text, not as a paged PDF", got)
	}

	// The same text, base64-encoded: the decoded length is derivable from the
	// encoding, so the estimate must follow it instead of the encoded length.
	encoded := map[string]any{
		"role": "user",
		"content": []any{map[string]any{"type": "document", "source": map[string]any{
			"type":       "base64",
			"media_type": "text/plain",
			"data":       base64.StdEncoding.EncodeToString([]byte(longString(40000))),
		}}},
	}
	if got := estimateMessageContentTokens(encoded, estimatorBlobEstimate); got < 9000 || got > 11000 {
		t.Fatalf("base64 text document estimate = %d, want ~10004 (40000 decoded characters)", got)
	}

	// A PDF keeps the paged allowance: bytes per page differ by two orders of
	// magnitude between a text page and a scanned one, so the payload length is
	// not a page count.
	pdf := map[string]any{
		"role": "user",
		"content": []any{map[string]any{"type": "document", "source": map[string]any{
			"type":       "base64",
			"media_type": "application/pdf",
			"data":       blobPayload(300000),
		}}},
	}
	if got := estimateMessageContentTokens(pdf, estimatorBlobEstimate); got != documentTokenCost+perMessageOverhead {
		t.Fatalf("PDF estimate = %d, want the paged allowance %d", got, documentTokenCost+perMessageOverhead)
	}

	// A source we cannot read — a URL, a file id, an empty text payload — is not
	// free: the allowance is the only bound we have, and charging 4 tokens lets a
	// remote 300k-character document go out uncounted.
	for name, source := range map[string]map[string]any{
		"url":   {"type": "url", "url": "https://example.com/report.txt", "media_type": "text/plain"},
		"file":  {"type": "file", "file_id": "file_01", "media_type": "text/plain"},
		"empty": {"type": "text", "media_type": "text/plain", "data": ""},
	} {
		msg := map[string]any{"role": "user", "content": []any{map[string]any{"type": "document", "source": source}}}
		if got := estimateMessageContentTokens(msg, estimatorBlobEstimate); got != documentTokenCost+perMessageOverhead {
			t.Fatalf("%s-sourced document estimate = %d, want the allowance %d: an unreadable source must not become free", name, got, documentTokenCost+perMessageOverhead)
		}
	}
}

// TestBlobTokens_StructuredTextInUnknownBlockIsKept pins the boundary of the
// payload redaction: a long string that is not an encoding is text the API
// charges, and dropping it would undercount in the overflow direction.
func TestBlobTokens_StructuredTextInUnknownBlockIsKept(t *testing.T) {
	// 30k characters of minified JSON: no spaces, but not a Base64 alphabet.
	structured := strings.Repeat(`{"a":1,"b":2},`, 2500)
	msg := map[string]any{
		"role": "user",
		"content": []any{map[string]any{
			"type":    "web_fetch_tool_result",
			"content": []any{map[string]any{"text": structured}},
		}},
	}
	if got := estimateMessageContentTokens(msg, estimatorBlobEstimate); got < 6000 {
		t.Fatalf("structured text estimate = %d, want ~7500: minified JSON is charged as text", got)
	}

	// The redaction also covers map keys, not only values.
	keyed := map[string]any{
		"role": "user",
		"content": []any{map[string]any{
			"type":             "unknown_block",
			blobPayload(20000): "short",
		}},
	}
	if got := estimateMessageContentTokens(keyed, estimatorBlobEstimate); got > 2000 {
		t.Fatalf("unknown block estimate = %d, want the encoded key redacted", got)
	}
}
