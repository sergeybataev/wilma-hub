# LiteLLM-Only Three-Tier Intelligence Routing

All three LLM tiers—fast `decision` screening, `flash` translation/extraction/daily digest synthesis, and `thinking` monthly longitudinal reporting—route through a single OpenAI-compatible LiteLLM seam with per-tier model names configured in the database rather than importing cloud-specific vendor SDKs (such as Google Vertex AI or Anthropic Go SDKs). This keeps the public Go codebase vendor-agnostic and delegates regional data residency (e.g., EU Vertex AI routing), model upgrades, fallback policies, and spend observability centrally to LiteLLM.
