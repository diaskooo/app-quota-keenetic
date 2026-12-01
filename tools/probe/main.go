// Command probe is an M1 platform probe: it polls the local RCI API like the real service will,
// serves a small HTTP status page, and logs its own memory footprint. Not part of the product.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

type stats struct {
	mu        sync.Mutex
	Started   time.Time `json:"started"`
	Polls     int       `json:"polls"`
	Errors    int       `json:"errors"`
	LastError string    `json:"last_error,omitempty"`
	LastBytes int       `json:"last_response_bytes"`
	LastMs    int64     `json:"last_poll_ms"`
	VmRSSkB   int       `json:"vm_rss_kb"`
	VmHWMkB   int       `json:"vm_hwm_kb"`
}

func main() {
	rci := flag.String("rci", "http://127.0.0.1:79/rci/", "RCI endpoint")
	listen := flag.String("listen", "127.0.0.1:8091", "HTTP listen address")
	interval := flag.Duration("interval", 5*time.Second, "poll interval")
	macs := flag.String("macs", "", "comma-separated MACs to poll rrd for")
	apps := flag.String("apps", "28,223,771,1020,2087,2092", "comma-separated application ids")
	once := flag.Bool("once", false, "poll once, print the raw response and exit")
	flag.Parse()

	body := buildRequest(strings.Split(*macs, ","), strings.Split(*apps, ","))
	client := &http.Client{Timeout: 5 * time.Second}

	if *once {
		resp, err := post(client, *rci, body)
		if err != nil {
			log.Fatal(err)
		}
		os.Stdout.Write(resp)
		return
	}

	st := &stats{Started: time.Now()}
	go func() {
		for range time.Tick(*interval) {
			t0 := time.Now()
			resp, err := post(client, *rci, body)
			rss, hwm := readMem()
			st.mu.Lock()
			st.Polls++
			st.LastMs = time.Since(t0).Milliseconds()
			st.VmRSSkB, st.VmHWMkB = rss, hwm
			if err != nil {
				st.Errors++
				st.LastError = err.Error()
			} else {
				st.LastBytes = len(resp)
			}
			st.mu.Unlock()
		}
	}()
	go func() {
		for range time.Tick(time.Minute) {
			st.mu.Lock()
			log.Printf("polls=%d errors=%d rss_kb=%d hwm_kb=%d last_ms=%d", st.Polls, st.Errors, st.VmRSSkB, st.VmHWMkB, st.LastMs)
			st.mu.Unlock()
		}
	}()

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		json.NewEncoder(w).Encode(map[string]any{
			"stats":   st,
			"host":    r.Host,
			"origin":  r.Header.Get("Origin"),
			"headers": r.Header,
		})
	})
	log.Printf("probe listening on %s, polling %s every %s", *listen, *rci, *interval)
	log.Fatal(http.ListenAndServe(*listen, nil))
}

func buildRequest(macs, apps []string) []byte {
	var cmds []map[string]any
	cmds = append(cmds, map[string]any{"show": map[string]any{"system": map[string]any{}}})
	cmds = append(cmds, map[string]any{"show": map[string]any{"ntce": map[string]any{"status": map[string]any{}}}})
	for _, mac := range macs {
		mac = strings.TrimSpace(mac)
		if mac == "" {
			continue
		}
		for _, app := range apps {
			var id int
			fmt.Sscan(strings.TrimSpace(app), &id)
			cmds = append(cmds, map[string]any{"show": map[string]any{"ntce": map[string]any{"rrd": map[string]any{
				"mac": mac, "application": true, "application-id": id, "attrib": "sumbytes", "detail": 1,
			}}}})
		}
	}
	b, _ := json.Marshal(cmds)
	return b
}

func post(c *http.Client, url string, body []byte) ([]byte, error) {
	resp, err := c.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return b, fmt.Errorf("HTTP %d: %.200s", resp.StatusCode, b)
	}
	return b, nil
}

func readMem() (rss, hwm int) {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var v int
		switch {
		case strings.HasPrefix(sc.Text(), "VmRSS:"):
			fmt.Sscanf(strings.TrimPrefix(sc.Text(), "VmRSS:"), "%d", &v)
			rss = v
		case strings.HasPrefix(sc.Text(), "VmHWM:"):
			fmt.Sscanf(strings.TrimPrefix(sc.Text(), "VmHWM:"), "%d", &v)
			hwm = v
		}
	}
	return rss, hwm
}
