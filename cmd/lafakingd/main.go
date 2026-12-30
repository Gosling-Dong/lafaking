// lafakingd — lafaking orchestration server.
package main

import (
	"context"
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
		RedisAddr:           os.Getenv("LAFACING_REDIS_ADDR"), // empty => in-memory lease
		PGDSN:               os.Getenv("LAFACING_PG_DSN"),     // empty => records stay in-memory
		ApprovalTTL:         5 * time.Minute,
	}
	srv := server.New(cfg)
	addr := getenv("LAFACING_ADDR", ":8080")
	log.Printf("[lafakingd] listening on %s (mock LLM: %v, durable: %v)", addr, cfg.OpenAICompatAPIKey == "", cfg.PGDSN != "")
	log.Printf("[lafakingd] dev user token: %s", server.DevUserToken)
	log.Printf("[lafakingd] lease store: %s (tick %s)",
		map[bool]string{true: "redis", false: "in-memory"}[cfg.RedisAddr != ""], srv.TickInterval())
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	srv.StartRoutines(ctx) // P1-3: 例程调度循环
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
