package domain

import "testing"

func TestCodeupReviewRunMRFallbackCannotTrustReportsOrTelemetry(t *testing.T) {
	for _, run := range []Run{
		{Artifacts: []Artifact{{Name: "mr-body", Content: "https://codeup.aliyun.com/org/repo/change/7"}}},
		{Telemetry: []TelemetryEvent{{Attributes: map[string]any{"url": "https://codeup.aliyun.com/org/repo/change/7"}}}},
	} {
		if mrs := ResolveRunDeliveryMRs(run, nil); len(mrs) != 0 {
			t.Fatalf("Codeup accepted untrusted fallback: %+v", mrs)
		}
	}
}
