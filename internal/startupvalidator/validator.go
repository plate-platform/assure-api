// Package startupvalidator enforces plan §5.4 / §7.5 boot-time rules:
//
//	Rule 1 (BYOK):       if any CUSTOMER_*_API_KEY is set, PLATE_CUSTOMER_ID must be set.
//	Rule 2 (envs):       if PLATE_ENV ∈ {sandbox, staging, prod}, one of
//	                     PLATE_CUSTOMER_ID or PLATE_INTERNAL_DEPLOYMENT=true must be set.
//	Rule 3 (PLATE_ENV):  must be one of {dev, staging, prod, sandbox}.
//
// Also resolves per-provider payer/credential_source state and mirrors
// CUSTOMER_*_API_KEY into <provider>_API_KEY so the AI service uses the
// customer's key transparently.
package startupvalidator

import (
	"fmt"
	"os"

	"github.com/plate-platform/assure-api/internal/costreporter"
)

type Config struct {
	PlateEnv          string                                                              // dev | staging | prod | sandbox
	CustomerID        string                                                              // empty when InternalDeployment=true
	InternalDeployment bool                                                                // PLATE_INTERNAL_DEPLOYMENT
	ProviderPayer     map[costreporter.CanonicalProvider]costreporter.ProviderPayerState // ready for costreporter
}

var validEnvs = map[string]struct{}{
	"dev": {}, "staging": {}, "prod": {}, "sandbox": {},
}

// ValidateOrExit checks the three rules. On any failure it prints a clear
// error and calls os.Exit(1). Returns the resolved config on success.
func ValidateOrExit() Config {
	var errs []string

	plateEnv := os.Getenv("PLATE_ENV")
	if plateEnv == "" {
		errs = append(errs, "PLATE_ENV is required (one of: dev, staging, prod, sandbox)")
	} else if _, ok := validEnvs[plateEnv]; !ok {
		errs = append(errs, fmt.Sprintf("PLATE_ENV=%s is invalid (allowed: dev, staging, prod, sandbox)", plateEnv))
	}

	hasCustomerKey := os.Getenv("CUSTOMER_ANTHROPIC_API_KEY") != "" ||
		os.Getenv("CUSTOMER_OPENAI_API_KEY") != "" ||
		os.Getenv("CUSTOMER_GEMINI_API_KEY") != ""
	customerID := os.Getenv("PLATE_CUSTOMER_ID")
	if hasCustomerKey && customerID == "" {
		errs = append(errs, "PLATE_CUSTOMER_ID is required when any CUSTOMER_*_API_KEY is set (BYOK)")
	}

	internal := isTrue(os.Getenv("PLATE_INTERNAL_DEPLOYMENT"))
	if plateEnv != "" && plateEnv != "dev" && customerID == "" && !internal {
		errs = append(errs, fmt.Sprintf(
			"In PLATE_ENV=%s, one of these must be set: PLATE_CUSTOMER_ID (customer-facing) OR PLATE_INTERNAL_DEPLOYMENT=true (Plate internal)",
			plateEnv,
		))
	}

	if len(errs) > 0 {
		fmt.Fprintln(os.Stderr, "[assure-api] FATAL: startup validation failed:")
		for _, e := range errs {
			fmt.Fprintln(os.Stderr, "  - "+e)
		}
		os.Exit(1)
	}

	providerPayer := resolveProviderPayer()

	fmt.Printf("[assure-api] Startup OK — PLATE_ENV=%s, customer_id=%s, payer={anthropic:%s, openai:%s, google:%s}\n",
		plateEnv, customerOrInternal(customerID),
		providerPayer[costreporter.ProviderAnthropic].Payer,
		providerPayer[costreporter.ProviderOpenAI].Payer,
		providerPayer[costreporter.ProviderGoogle].Payer,
	)

	return Config{
		PlateEnv:           plateEnv,
		CustomerID:         customerID,
		InternalDeployment: internal,
		ProviderPayer:      providerPayer,
	}
}

// resolveProviderPayer decides per-provider payer and credential_source,
// mirrors CUSTOMER_* keys into the standard env vars so AI service
// providers pick them up.
func resolveProviderPayer() map[costreporter.CanonicalProvider]costreporter.ProviderPayerState {
	return map[costreporter.CanonicalProvider]costreporter.ProviderPayerState{
		costreporter.ProviderAnthropic: resolveOne("ANTHROPIC_API_KEY", "CUSTOMER_ANTHROPIC_API_KEY"),
		costreporter.ProviderOpenAI:    resolveOne("OPENAI_API_KEY", "CUSTOMER_OPENAI_API_KEY"),
		costreporter.ProviderGoogle:    resolveOne("GEMINI_API_KEY", "CUSTOMER_GEMINI_API_KEY"),
	}
}

func resolveOne(plateVar, customerVar string) costreporter.ProviderPayerState {
	if v := os.Getenv(customerVar); v != "" {
		// Mirror customer key into the plate var so existing code paths
		// (config loader, AI service) pick it up transparently.
		_ = os.Setenv(plateVar, v)
		return costreporter.ProviderPayerState{
			Payer:            "customer_byok",
			CredentialSource: "customer_key",
		}
	}
	return costreporter.ProviderPayerState{
		Payer:            "plate_managed",
		CredentialSource: "plate_env_key",
	}
}

func customerOrInternal(s string) string {
	if s == "" {
		return "<internal>"
	}
	return s
}

func isTrue(s string) bool {
	return s == "true" || s == "TRUE" || s == "1"
}
