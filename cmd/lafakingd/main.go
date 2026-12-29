// lafakingd — lafaking orchestration server.
package main

import (
	"log"
	"net/http"
	"os"
	"time"

	"github.com/Gosling-Dong/lafaking/internal/server"
)

func main() {
	cfg := server.Config{
		DataRoot:            getenv("LAFACING_DATA_ROOT", "data"),
		OpenAICompatBaseURL: os.Getenv("LAFACING_LLM_BASE_URL"), // empty => mock
		OpenAICompatAPIKey:  os.Getenv("LAFACING_LLM_API_KEY"),  // empty => mock
		OpenAICompatModel:   os.Getenv("LAFACING_LLM_MODEL"),
		ApprovalTTL:         5 * time.Minute,
	}
	srv := server.New(cfg)
	addr := getenv("LAFACING_ADDR", ":8080")
	log.Printf("[lafakingd] listening on %s (mock LLM: %v)", addr, cfg.OpenAICompatAPIKey == "")
	log.Printf("[lafakingd] dev user token: %s", server.DevUserToken)
	if err := http.ListenAndServe(addr, srv.Routes()); err != nil {
		log.Fatal(err)
	}
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
