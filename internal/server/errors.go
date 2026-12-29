package server

import "errors"

var errLLMNotWired = errors.New("openai-compat provider transport not wired in P0; use mock provider (unset LAFACING_LLM_API_KEY)")
