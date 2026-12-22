package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestClassifyImageBillingTier(t *testing.T) {
	tests := []struct {
		name     string
		size     string
		wantTier string
		wantOK   bool
	}{
		{name: "explicit 2k square", size: "2048x2048", wantTier: "2K", wantOK: true},
		{name: "explicit 2k landscape", size: "2048x1152", wantTier: "2K", wantOK: true},
		{name: "explicit 4k landscape", size: "3840x2160", wantTier: "4K", wantOK: true},
		{name: "explicit 4k portrait", size: "2160x3840", wantTier: "4K", wantOK: true},
		{name: "explicit 8k landscape", size: "7680x4320", wantTier: "8K", wantOK: true},
		{name: "explicit 8k square", size: "8192x8192", wantTier: "8K", wantOK: true},
		{name: "long edge 8k", size: "10880x6120", wantTier: "8K", wantOK: true},
		{name: "tier string 8k", size: "8k", wantTier: "8K", wantOK: true},
		{name: "long edge 1k", size: "1024X768", wantTier: "1K", wantOK: true},
		{name: "long edge 2k", size: "1280x768", wantTier: "2K", wantOK: true},
		{name: "long edge 4k", size: "2560x1600", wantTier: "4K", wantOK: true},
		{name: "tier string 1k", size: "1k", wantTier: "1K", wantOK: true},
		{name: "empty", size: "", wantOK: false},
		{name: "auto", size: "auto", wantOK: false},
		{name: "invalid", size: "not-a-size", wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotTier, gotOK := ClassifyImageBillingTier(tt.size)
			require.Equal(t, tt.wantOK, gotOK)
			require.Equal(t, tt.wantTier, gotTier)
		})
	}
}

func TestResolveImageBillingSize(t *testing.T) {
	tests := []struct {
		name          string
		inputSize     string
		outputSizes   []string
		wantBilling   string
		wantOutput    string
		wantSource    string
		wantBreakdown map[string]int
	}{
		{
			name:          "output wins over input",
			inputSize:     "1024x1024",
			outputSizes:   []string{"3840x2160"},
			wantBilling:   "4K",
			wantOutput:    "3840x2160",
			wantSource:    ImageSizeSourceOutput,
			wantBreakdown: map[string]int{"4K": 1},
		},
		{
			name:        "input fallback",
			inputSize:   "1024x1024",
			wantBilling: "1K",
			wantSource:  ImageSizeSourceInput,
		},
		{
			name:        "auto defaults",
			inputSize:   "auto",
			wantBilling: "2K",
			wantSource:  ImageSizeSourceDefault,
		},
		{
			name:        "empty defaults",
			inputSize:   "",
			wantBilling: "2K",
			wantSource:  ImageSizeSourceDefault,
		},
		{
			name:        "invalid defaults",
			inputSize:   "largest",
			wantBilling: "2K",
			wantSource:  ImageSizeSourceDefault,
		},
		{
			name:          "mixed output chooses highest tier",
			inputSize:     "1024x1024",
			outputSizes:   []string{"1024x1024", "3840x2160", "1280x720"},
			wantBilling:   "4K",
			wantOutput:    "1024x1024",
			wantSource:    ImageSizeSourceOutput,
			wantBreakdown: map[string]int{"1K": 1, "2K": 1, "4K": 1},
		},
		{
			name:        "unparseable output falls back to parseable input",
			inputSize:   "2048x1152",
			outputSizes: []string{"auto"},
			wantBilling: "2K",
			wantOutput:  "auto",
			wantSource:  ImageSizeSourceInput,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ResolveImageBillingSize(tt.inputSize, tt.outputSizes)
			require.Equal(t, tt.wantBilling, got.BillingSize)
			require.Equal(t, tt.inputSize, got.InputSize)
			require.Equal(t, tt.wantOutput, got.OutputSize)
			require.Equal(t, tt.wantSource, got.Source)
			require.Equal(t, tt.wantBreakdown, got.Breakdown)
		})
	}
}

func TestExtractModelMinimumImageBillingTier(t *testing.T) {
	tests := []struct {
		name   string
		models []string
		want   string
	}{
		{name: "gpt-image-2.6-2k", models: []string{"gpt-image-2.6-2k"}, want: ImageBillingSize2K},
		{name: "gpt-image-2.5-2k", models: []string{"gpt-image-2.5-2k"}, want: ImageBillingSize2K},
		{name: "gpt-image-2.6-4k", models: []string{"gpt-image-2.6-4k"}, want: ImageBillingSize4K},
		{name: "gpt-image-2.5-4k", models: []string{"gpt-image-2.5-4k"}, want: ImageBillingSize4K},
		{name: "underscore uppercase 2K", models: []string{"gemini-3-pro-image_2K"}, want: ImageBillingSize2K},
		{name: "underscore uppercase 4K", models: []string{"gemini-3-pro-image_4K"}, want: ImageBillingSize4K},
		{name: "regular image model", models: []string{"gpt-image-2.6-sunburst"}, want: ""},
		{name: "context window suffix 32k does not match", models: []string{"gpt-4-32k"}, want: ""},
		{name: "requested alias plus mapped upstream", models: []string{"gpt-image-2.6-sunburst-t", "gpt-image-2.6-2k"}, want: ImageBillingSize2K},
		{name: "highest tier wins across candidates", models: []string{"gpt-image-2.6-2k", "gpt-image-2.6-4k"}, want: ImageBillingSize4K},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, ExtractModelMinimumImageBillingTier(tt.models...))
		})
	}
}

func TestApplyOpenAIImageBillingResolution_ModelSuffixFloor(t *testing.T) {
	t.Run("2k model lifts 1024x1024 output to 2K while preserving output metadata", func(t *testing.T) {
		res := &OpenAIForwardResult{
			Model:            "gpt-image-2.6-2k",
			UpstreamModel:    "gpt-image-2.6-sunburst-t",
			ImageCount:       1,
			ImageInputSize:   "1024x1024",
			ImageOutputSizes: []string{"1024x1024"},
		}
		ApplyOpenAIImageBillingResolution(res)
		require.Equal(t, ImageBillingSize2K, res.ImageSize)
		require.Equal(t, "1024x1024", res.ImageInputSize)
		require.Equal(t, "1024x1024", res.ImageOutputSize)
		require.Equal(t, ImageSizeSourceOutput, res.ImageSizeSource)
		require.Equal(t, map[string]int{ImageBillingSize1K: 1}, res.ImageSizeBreakdown)
	})

	t.Run("4k model lifts 2K default and 2048x2048 output to 4K", func(t *testing.T) {
		resDefault := &OpenAIForwardResult{
			Model:      "gpt-image-2.5-4k",
			ImageCount: 1,
		}
		ApplyOpenAIImageBillingResolution(resDefault)
		require.Equal(t, ImageBillingSize4K, resDefault.ImageSize)
		require.Equal(t, ImageSizeSourceDefault, resDefault.ImageSizeSource)

		res2K := &OpenAIForwardResult{
			Model:            "gpt-image-2.6-4k",
			ImageCount:       1,
			ImageOutputSizes: []string{"2048x2048"},
		}
		ApplyOpenAIImageBillingResolution(res2K)
		require.Equal(t, ImageBillingSize4K, res2K.ImageSize)
		require.Equal(t, "2048x2048", res2K.ImageOutputSize)
		require.Equal(t, ImageSizeSourceOutput, res2K.ImageSizeSource)
	})

	t.Run("2k floor never downgrades 4K actual output", func(t *testing.T) {
		res := &OpenAIForwardResult{
			Model:            "gpt-image-2.6-2k",
			ImageCount:       1,
			ImageInputSize:   "1024x1024",
			ImageOutputSizes: []string{"3840x2160"},
		}
		ApplyOpenAIImageBillingResolution(res)
		require.Equal(t, ImageBillingSize4K, res.ImageSize)
		require.Equal(t, "3840x2160", res.ImageOutputSize)
		require.Equal(t, ImageSizeSourceOutput, res.ImageSizeSource)
	})

	t.Run("extra original model enforces floor after channel remap", func(t *testing.T) {
		res := &OpenAIForwardResult{
			Model:            "gpt-image-2.6-sunburst",
			UpstreamModel:    "gpt-image-2.6-sunburst-t",
			ImageCount:       1,
			ImageInputSize:   "1024x1024",
			ImageOutputSizes: []string{"1024x1024"},
		}
		ApplyOpenAIImageBillingResolution(res, "gpt-image-2.6-2k")
		require.Equal(t, ImageBillingSize2K, res.ImageSize)
		require.Equal(t, ImageSizeSourceOutput, res.ImageSizeSource)
	})

	t.Run("regular model stays 1K for 1024x1024 output", func(t *testing.T) {
		res := &OpenAIForwardResult{
			Model:            "gpt-image-2.6-sunburst",
			ImageCount:       1,
			ImageInputSize:   "1024x1024",
			ImageOutputSizes: []string{"1024x1024"},
		}
		ApplyOpenAIImageBillingResolution(res)
		require.Equal(t, ImageBillingSize1K, res.ImageSize)
		require.Equal(t, ImageSizeSourceOutput, res.ImageSizeSource)
	})
}

func TestApplyForwardImageBillingResolution_ModelSuffixFloor(t *testing.T) {
	res := &ForwardResult{
		Model:          "gemini-3-pro-image",
		ImageCount:     1,
		ImageInputSize: "1024x1024",
	}
	ApplyForwardImageBillingResolution(res, "gemini-3-pro-image-2k")
	require.Equal(t, ImageBillingSize2K, res.ImageSize)
	require.Equal(t, "1024x1024", res.ImageInputSize)
	require.Equal(t, ImageSizeSourceInput, res.ImageSizeSource)
}
