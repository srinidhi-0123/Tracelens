package main

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"
	"tracelens/internal/ratelimiter"
)

func main() {
	backendURL, err := url.Parse("http://localhost:9000")
	if err != nil {
		log.Fatal(err)
	}

	transport := &http.Transport{
		ResponseHeaderTimeout: 2 * time.Second,
	}

	proxy := httputil.NewSingleHostReverseProxy(backendURL)
	proxy.Transport = transport

	limiter := ratelimiter.NewLimiter(5, 1)

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {

		// Extract client IP address
		clientIP, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			http.Error(w, "Invalid client address", http.StatusBadRequest)
			return
		}

		// Check rate limit
		if !limiter.Allow(clientIP) {
			http.Error(w, "Rate limit exceeded", http.StatusTooManyRequests)
			return
		}

		fmt.Println("Incoming request from:", clientIP)
		fmt.Println("Incoming request headers:")
		fmt.Println(r.Header)

		// Forward allowed requests to backend
		proxy.ServeHTTP(w, r)
	})
	fmt.Println("TraceLens server starting on port 8080...")

	err = http.ListenAndServe(":8080", nil)
	if err != nil {
		log.Fatal(err)
	}
}
