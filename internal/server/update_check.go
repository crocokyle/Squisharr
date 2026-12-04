package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crocokyle/Squisharr/internal/version"
)

const (
	defaultGHCRBaseURL = "https://ghcr.io"
	defaultGHCRRepo    = "crocokyle/squisharr"
	updateCheckTTL     = 5 * time.Minute
)

type updateCheckState struct {
	mu              sync.Mutex
	latestVersion   string
	updateAvailable bool
	checkedAt       time.Time
	checking        bool
}

func (s *Server) startUpdateChecker() {
	if os.Getenv("SQUISHARR_DISABLE_UPDATE_CHECK") == "1" {
		return
	}
	s.refreshUpdateInfo(defaultGHCRBaseURL, defaultGHCRRepo)
	ticker := time.NewTicker(updateCheckTTL)
	defer ticker.Stop()
	for range ticker.C {
		if os.Getenv("SQUISHARR_DISABLE_UPDATE_CHECK") == "1" {
			return
		}
		s.refreshUpdateInfo(defaultGHCRBaseURL, defaultGHCRRepo)
	}
}

func (s *Server) getUpdateInfo() (latest string, available bool) {
	if os.Getenv("SQUISHARR_DISABLE_UPDATE_CHECK") == "1" {
		return "", false
	}
	s.updateState.mu.Lock()
	latest = s.updateState.latestVersion
	available = s.updateState.updateAvailable
	stale := s.updateState.checkedAt.IsZero() || time.Since(s.updateState.checkedAt) > updateCheckTTL
	alreadyChecking := s.updateState.checking
	if stale && !alreadyChecking {
		s.updateState.checking = true
		go s.refreshUpdateInfo(defaultGHCRBaseURL, defaultGHCRRepo)
	}
	s.updateState.mu.Unlock()
	return latest, available
}

func (s *Server) refreshUpdateInfo(baseURL, repo string) {
	defer func() {
		s.updateState.mu.Lock()
		s.updateState.checking = false
		s.updateState.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	latest, err := fetchLatestPublishedVersion(ctx, baseURL, repo)

	s.updateState.mu.Lock()
	s.updateState.checkedAt = time.Now()
	if err == nil && latest != "" {
		s.updateState.latestVersion = latest
		s.updateState.updateAvailable = compareSemver(latest, version.Version) > 0
	}
	s.updateState.mu.Unlock()
}

func fetchLatestPublishedVersion(ctx context.Context, baseURL, repo string) (string, error) {
	baseURL = strings.TrimRight(baseURL, "/")
	client := &http.Client{Timeout: 5 * time.Second}

	tokenURL := fmt.Sprintf("%s/token?service=ghcr.io&scope=repository:%s:pull", baseURL, repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, tokenURL, nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	var tokResp struct {
		Token string `json:"token"`
	}
	err = json.NewDecoder(resp.Body).Decode(&tokResp)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || tokResp.Token == "" {
		return "", fmt.Errorf("ghcr token status=%d err=%v", resp.StatusCode, err)
	}

	tagsURL := fmt.Sprintf("%s/v2/%s/tags/list", baseURL, repo)
	treq, err := http.NewRequestWithContext(ctx, http.MethodGet, tagsURL, nil)
	if err != nil {
		return "", err
	}
	treq.Header.Set("Authorization", "Bearer "+tokResp.Token)
	tresp, err := client.Do(treq)
	if err != nil {
		return "", err
	}
	var tagsResp struct {
		Tags []string `json:"tags"`
	}
	err = json.NewDecoder(tresp.Body).Decode(&tagsResp)
	_ = tresp.Body.Close()
	if err != nil || tresp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("ghcr tags status=%d err=%v", tresp.StatusCode, err)
	}

	best := ""
	for _, tag := range tagsResp.Tags {
		norm := strings.TrimPrefix(strings.TrimSpace(tag), "v")
		if _, ok := parseSemver(norm); !ok {
			continue
		}
		if best == "" || compareSemver(norm, best) > 0 {
			best = norm
		}
	}
	return best, nil
}

func parseSemver(v string) ([3]int, bool) {
	var out [3]int
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i := 0; i < 3; i++ {
		n, err := strconv.Atoi(parts[i])
		if err != nil || n < 0 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

func compareSemver(a, b string) int {
	pa, okA := parseSemver(a)
	pb, okB := parseSemver(b)
	if !okA || !okB {
		return 0
	}
	for i := 0; i < 3; i++ {
		if pa[i] < pb[i] {
			return -1
		}
		if pa[i] > pb[i] {
			return 1
		}
	}
	return 0
}
