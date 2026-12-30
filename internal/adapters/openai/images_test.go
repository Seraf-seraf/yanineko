package openaiadapter

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Seraf-seraf/yanineko/internal/domain"
)

func testJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 90, A: 255})
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 75}); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestGenerateUsesFlareHighAndReturnsVerifiedJPEG(t *testing.T) {
	for _, spec := range []domain.ImageSpec{{Width: 1280, Height: 720}, {Width: 720, Height: 1280}} {
		t.Run(strings.Join([]string{strconv.Itoa(spec.Width), strconv.Itoa(spec.Height)}, "x"), func(t *testing.T) {
			jpegBytes := testJPEG(t, spec.Width, spec.Height)
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/images/generations" {
					t.Errorf("path %s %s", r.Method, r.URL.Path)
				}
				if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
					t.Errorf("authorization %q", got)
				}
				var req map[string]any
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				expected := map[string]any{
					"model": "gpt-image-2.6-flare", "prompt": "cat at sunset",
					"n": float64(1), "quality": "high", "complexity": "high",
					"size":          strconv.Itoa(spec.Width) + "x" + strconv.Itoa(spec.Height),
					"output_format": "jpeg", "output_compression": float64(100),
					"background": "opaque", "moderation": "auto", "partial_images": float64(0),
					"stream": false, "safety_identifier": strings.Repeat("a", 64),
				}
				if !jsonEqual(req, expected) {
					t.Errorf("request = %#v, want %#v", req, expected)
				}
				writeImageJSON(t, w, map[string]any{
					"created": 1,
					"size":    strconv.Itoa(spec.Width) + "x" + strconv.Itoa(spec.Height),
					"data":    []any{map[string]string{"b64_json": base64.StdEncoding.EncodeToString(jpegBytes)}},
					"usage": map[string]any{
						"input_tokens":          17,
						"input_tokens_details":  map[string]int{"image_tokens": 0, "text_tokens": 17},
						"output_tokens":         947,
						"total_tokens":          964,
						"output_tokens_details": map[string]int{"image_tokens": 947, "text_tokens": 0},
					},
				})
			}))
			defer server.Close()
			generator, err := NewImageGenerator("test-key", server.URL+"/v1")
			if err != nil {
				t.Fatal(err)
			}
			got, err := generator.Generate(context.Background(), "cat at sunset", spec, strings.Repeat("a", 64))
			if err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 || !bytes.Equal(got.JPEG, jpegBytes) {
				t.Fatalf("calls=%d, returned bytes differ", calls.Load())
			}
			if got.InputTokens != 17 || got.OutputTokens != 947 {
				t.Fatalf("unexpected usage: %+v", got)
			}
		})
	}
}

func TestGenerateDoesNotRetryRejectedRequest(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"slow down","type":"rate_limit_error"}}`))
	}))
	defer server.Close()
	generator, err := NewImageGenerator("test-key", server.URL+"/v1")
	if err != nil {
		t.Fatal(err)
	}
	_, err = generator.Generate(context.Background(), "cat", domain.ImageSpec{Width: 1280, Height: 720}, strings.Repeat("a", 64))
	if err == nil || err.Error() != "generation_rate_limit" || calls.Load() != 1 {
		t.Fatalf("Generate() = %v after %d requests, want one failed request", err, calls.Load())
	}
}

func TestValidateJPEGRejectsInvalidOrWrongDimensions(t *testing.T) {
	valid := testJPEG(t, 1280, 720)
	for _, tc := range []struct {
		name string
		data []byte
		spec domain.ImageSpec
	}{
		{"truncated", valid[:len(valid)/2], domain.ImageSpec{Width: 1280, Height: 720}},
		{"dimensions", valid, domain.ImageSpec{Width: 720, Height: 1280}},
		{"too large", append(append([]byte(nil), valid...), make([]byte, domain.MaxJPEGBytes-len(valid)+1)...), domain.ImageSpec{Width: 1280, Height: 720}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateJPEG(tc.data, tc.spec); err == nil {
				t.Fatal("ValidateJPEG accepted invalid JPEG")
			}
		})
	}
}

func TestGenerateRejectsInvalidResponseAndDoesNotRetry(t *testing.T) {
	valid := base64.StdEncoding.EncodeToString(testJPEG(t, 1280, 720))
	for _, tc := range []struct {
		name string
		data []any
		spec domain.ImageSpec
	}{
		{"empty result", nil, domain.ImageSpec{Width: 1280, Height: 720}},
		{"malformed base64", []any{map[string]string{"b64_json": "!!!"}}, domain.ImageSpec{Width: 1280, Height: 720}},
		{"wrong dimensions", []any{map[string]string{"b64_json": valid}}, domain.ImageSpec{Width: 720, Height: 1280}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				writeImageJSON(t, w, map[string]any{"created": 1, "data": tc.data})
			}))
			defer server.Close()
			g, err := NewImageGenerator("test-key", server.URL+"/v1")
			if err != nil {
				t.Fatal(err)
			}
			_, err = g.Generate(context.Background(), "cat", tc.spec, strings.Repeat("b", 64))
			if err == nil || calls.Load() != 1 {
				t.Fatalf("err=%v calls=%d", err, calls.Load())
			}
		})
	}
}

func TestNewImageGeneratorRejectsUnsafeConfig(t *testing.T) {
	for _, tc := range [][2]string{
		{"", "https://api.openai.com/v1"},
		{"test-key", "http://example.com/v1"},
		{"test-key", "https://user:pass@example.com/v1"},
		{"test-key", "https://example.com/v1?token=x"},
	} {
		if _, err := NewImageGenerator(tc[0], tc[1]); err == nil {
			t.Errorf("accepted key/base URL %q %q", tc[0], tc[1])
		}
	}
}

func jsonEqual(a, b map[string]any) bool {
	left, _ := json.Marshal(a)
	right, _ := json.Marshal(b)
	return bytes.Equal(left, right)
}

func writeImageJSON(t *testing.T, w http.ResponseWriter, body any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil {
		t.Error(err)
	}
}
