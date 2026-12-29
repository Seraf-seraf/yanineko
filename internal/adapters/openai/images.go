package openaiadapter

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image/jpeg"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/Seraf-seraf/yanineko/internal/app"
	"github.com/Seraf-seraf/yanineko/internal/domain"
	openai "github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/packages/param"
)

const (
	ImageModelID = "gpt-image-2.6-flare"
)

var (
	ErrInvalidImageRequest   = errors.New("invalid image generation request")
	ErrImageGenerationFailed = errors.New("image generation failed")
	ErrInvalidGeneratedJPEG  = errors.New("generated JPEG is invalid")
)

type ImageGenerator struct {
	client openai.Client
}

var _ app.ImageGenerator = (*ImageGenerator)(nil)

func NewImageGenerator(apiKey, baseURL string) (*ImageGenerator, error) {
	if !validAPIKey(apiKey) || baseURL != "" && !validImageBaseURL(baseURL) {
		return nil, ErrInvalidImageRequest
	}
	options := []option.RequestOption{
		option.WithAPIKey(apiKey),
		option.WithMaxRetries(0),
		option.WithRequestTimeout(domain.GenerationWindow),
	}
	if baseURL != "" {
		options = append(options, option.WithBaseURL(baseURL))
	}
	return &ImageGenerator{client: openai.NewClient(options...)}, nil
}

func validAPIKey(value string) bool {
	if value == "" || strings.TrimSpace(value) != value {
		return false
	}
	for _, character := range value {
		if character < '!' || character > '~' {
			return false
		}
	}
	return true
}

func validImageBaseURL(value string) bool {
	if strings.ContainsAny(value, " \t\r\n\\?#") {
		return false
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.Opaque != "" {
		return false
	}
	if parsed.Scheme == "https" {
		return true
	}
	if parsed.Scheme != "http" {
		return false
	}
	host := strings.Trim(parsed.Hostname(), "[]")
	return strings.EqualFold(host, "localhost") || net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback()
}

func (g *ImageGenerator) Generate(ctx context.Context, prompt string, spec domain.ImageSpec, safetyIdentifier string) (app.ImageResult, error) {
	if strings.TrimSpace(prompt) == "" || !validImageSpec(spec) || safetyIdentifier == "" {
		return app.ImageResult{}, ErrInvalidImageRequest
	}
	if err := ctx.Err(); err != nil {
		return app.ImageResult{}, err
	}

	params := openai.ImageGenerateParams{
		Model:             openai.ImageModel(ImageModelID),
		Prompt:            prompt,
		N:                 param.NewOpt[int64](1),
		OutputCompression: param.NewOpt[int64](100),
		SafetyIdentifier:  param.NewOpt(safetyIdentifier),
		Background:        openai.ImageGenerateParamsBackgroundOpaque,
		Moderation:        openai.ImageGenerateParamsModerationAuto,
		OutputFormat:      openai.ImageGenerateParamsOutputFormatJPEG,
		Quality:           openai.ImageGenerateParamsQualityHigh,
		Size:              openai.ImageGenerateParamsSize(imageSpecName(spec)),
	}
	response, err := g.client.Images.Generate(ctx, params,
		option.WithJSONSet("complexity", "high"),
		option.WithJSONSet("stream", false),
		option.WithJSONSet("partial_images", 0),
	)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return app.ImageResult{}, ctxErr
		}
		return app.ImageResult{}, ErrImageGenerationFailed
	}
	if response == nil || len(response.Data) != 1 {
		return app.ImageResult{}, ErrImageGenerationFailed
	}
	if response.Size != "" && string(response.Size) != imageSpecName(spec) {
		return app.ImageResult{}, ErrInvalidGeneratedJPEG
	}
	encoded := response.Data[0].B64JSON
	maxEncodedBytes := base64.StdEncoding.EncodedLen(domain.MaxJPEGBytes)
	if len(encoded) == 0 || len(encoded) > maxEncodedBytes {
		return app.ImageResult{}, ErrInvalidGeneratedJPEG
	}
	jpegBytes, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return app.ImageResult{}, ErrInvalidGeneratedJPEG
	}
	if err := ValidateJPEG(jpegBytes, spec); err != nil {
		return app.ImageResult{}, err
	}
	return app.ImageResult{
		JPEG:         jpegBytes,
		InputTokens:  response.Usage.InputTokens,
		OutputTokens: response.Usage.OutputTokens,
	}, nil
}

func validImageSpec(spec domain.ImageSpec) bool {
	return spec == domain.Landscape.Spec() || spec == domain.Portrait.Spec()
}

func imageSpecName(spec domain.ImageSpec) string {
	return strconv.Itoa(spec.Width) + "x" + strconv.Itoa(spec.Height)
}

func ValidateJPEG(data []byte, spec domain.ImageSpec) error {
	if len(data) == 0 || len(data) > domain.MaxJPEGBytes || !validImageSpec(spec) {
		return ErrInvalidGeneratedJPEG
	}
	config, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || config.Width != spec.Width || config.Height != spec.Height {
		return ErrInvalidGeneratedJPEG
	}
	if _, err := jpeg.Decode(bytes.NewReader(data)); err != nil {
		return ErrInvalidGeneratedJPEG
	}
	return nil
}
