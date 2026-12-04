package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAccountOpenAIImageGenerationRoutingMode(t *testing.T) {
	tests := []struct {
		name    string
		account *Account
		want    string
	}{
		{
			name: "defaults to mixed",
			account: &Account{
				Platform: PlatformOpenAI,
			},
			want: OpenAIImageGenerationRoutingMixed,
		},
		{
			name: "top level routing mode wins",
			account: &Account{
				Platform: PlatformOpenAI,
				Extra: map[string]any{
					openAIImageGenerationRoutingExtraKey: OpenAIImageGenerationRoutingImageOnly,
				},
			},
			want: OpenAIImageGenerationRoutingImageOnly,
		},
		{
			name: "nested routing mode is normalized",
			account: &Account{
				Platform: PlatformOpenAI,
				Extra: map[string]any{
					PlatformOpenAI: map[string]any{
						openAIImageGenerationRoutingExtraKey: "text-only",
					},
				},
			},
			want: OpenAIImageGenerationRoutingTextOnly,
		},
		{
			name: "legacy disabled flag maps to text only",
			account: &Account{
				Platform: PlatformOpenAI,
				Extra: map[string]any{
					"openai_image_generation_enabled": false,
				},
			},
			want: OpenAIImageGenerationRoutingTextOnly,
		},
		{
			name: "top level routing mode overrides legacy disabled flag",
			account: &Account{
				Platform: PlatformOpenAI,
				Extra: map[string]any{
					openAIImageGenerationRoutingExtraKey: OpenAIImageGenerationRoutingImageOnly,
					"openai_image_generation_enabled":    false,
				},
			},
			want: OpenAIImageGenerationRoutingImageOnly,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, tt.account.OpenAIImageGenerationRoutingMode())
		})
	}
}

func TestAccountSupportsOpenAIImageGenerationRouting(t *testing.T) {
	account := &Account{
		Platform: PlatformOpenAI,
		Extra: map[string]any{
			openAIImageGenerationRoutingExtraKey: OpenAIImageGenerationRoutingTextOnly,
		},
	}

	require.False(t, account.SupportsOpenAIImageGenerationRouting(true))
	require.True(t, account.SupportsOpenAIImageGenerationRouting(false))

	account.Extra[openAIImageGenerationRoutingExtraKey] = OpenAIImageGenerationRoutingImageOnly
	require.True(t, account.SupportsOpenAIImageGenerationRouting(true))
	require.False(t, account.SupportsOpenAIImageGenerationRouting(false))
}

func TestOpenAISchedulerEnforcesImageGenerationRouting(t *testing.T) {
	textOnly := &Account{
		ID:          155,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Extra: map[string]any{
			openAIImageGenerationRoutingExtraKey: OpenAIImageGenerationRoutingTextOnly,
		},
	}
	imageOnly := &Account{
		ID:          35,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Status:      StatusActive,
		Schedulable: true,
		Extra: map[string]any{
			openAIImageGenerationRoutingExtraKey: OpenAIImageGenerationRoutingImageOnly,
		},
	}

	svc := &OpenAIGatewayService{}
	sched := &defaultOpenAIAccountScheduler{service: svc}
	textCtx := context.Background()
	imgCtx := WithOpenAIImageGenerationIntent(context.Background())

	// Legacy scheduler eligibility check
	require.Empty(t, openAICompatibleAccountEligibilityFailureReasonBeforeProfit(textCtx, textOnly, PlatformOpenAI, "gpt-6.2-sol", false, ""))
	require.Equal(t, "image_generation_routing_mismatch", openAICompatibleAccountEligibilityFailureReasonBeforeProfit(imgCtx, textOnly, PlatformOpenAI, "gpt-6.2-sol", false, ""))
	require.Equal(t, "image_generation_routing_mismatch", openAICompatibleAccountEligibilityFailureReasonBeforeProfit(textCtx, textOnly, PlatformOpenAI, "gpt-image-2.6-sunburst", false, ""))
	require.Equal(t, "image_generation_routing_mismatch", openAICompatibleAccountEligibilityFailureReasonBeforeProfit(textCtx, imageOnly, PlatformOpenAI, "gpt-6.2-sol", false, ""))
	require.Empty(t, openAICompatibleAccountEligibilityFailureReasonBeforeProfit(imgCtx, imageOnly, PlatformOpenAI, "gpt-image-2.6-sunburst", false, ""))

	// Advanced scheduler eligibility check
	ok, reason := sched.isAccountRequestCompatibleReason(textCtx, textOnly, OpenAIAccountScheduleRequest{RequestedModel: "gpt-6.2-sol"})
	require.True(t, ok)
	require.Empty(t, reason)

	ok, reason = sched.isAccountRequestCompatibleReason(imgCtx, textOnly, OpenAIAccountScheduleRequest{RequestedModel: "gpt-6.2-sol"})
	require.False(t, ok)
	require.Equal(t, "image_generation_routing_mismatch", reason)

	ok, reason = sched.isAccountRequestCompatibleReason(textCtx, imageOnly, OpenAIAccountScheduleRequest{RequestedModel: "gpt-6.2-sol"})
	require.False(t, ok)
	require.Equal(t, "image_generation_routing_mismatch", reason)

	ok, reason = sched.isAccountRequestCompatibleReason(imgCtx, imageOnly, OpenAIAccountScheduleRequest{RequestedModel: "gpt-image-2.6-sunburst"})
	require.True(t, ok)
	require.Empty(t, reason)
}
