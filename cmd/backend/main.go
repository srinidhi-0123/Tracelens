package main

import (
	"fmt"
	"log"
	"net/http"
	"time"
)

func main() {
	http.HandleFunc("/hello", func(w http.ResponseWriter, r *http.Request) {
		fmt.Println("Headers received by Backend:")
		fmt.Println("User-Agent:", r.Header.Get("User-Agent"))
		fmt.Println("Accept:", r.Header.Get("Accept"))

		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprintln(w, "Hello from Mock Backend!")
	})

	http.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(5 * time.Second)

		fmt.Fprintln(w, "Finally! Backend responded after 5 seconds.")
	})

	fmt.Println("Mock Backend starting on port 9000...")

	err := http.ListenAndServe(":9000", nil)
	if err != nil {
		log.Fatal(err)
	}
}
