package server

import (
	"encoding/json"
	"math"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/crocokyle/Squisharr/internal/preview"
)

type triviaQuestion struct {
	JobID        string   `json:"job_id"`
	ImageURL     string   `json:"image_url"`
	Title        string   `json:"title"`
	Options      []string `json:"options"`
	CorrectIndex int      `json:"correct_index"`
	Difficulty   string   `json:"difficulty"`
	Obscurity    int      `json:"obscurity"`
	Points       int      `json:"points"`
	Kind         string   `json:"kind"`
}

var (
	triviaTVEpisodeRe = regexp.MustCompile(`(?i)\s*[-._ ]+S\d{1,3}E\d{1,3}.*$`)
	triviaYearRe      = regexp.MustCompile(`\((\d{4})\)`)
	triviaSeasonDirRe = regexp.MustCompile(`(?i)^season\s*\d+$`)
	triviaFranchiseRe = regexp.MustCompile(`(?i)\b(part\s+[ivx\d]+|chapter\s+\d+|vol\.?\s*\d+|[2-9]|ii|iii|iv)\b`)
)

func parseTriviaTitle(rawPath string) (title string, year int, isTV bool) {
	base := filepath.Base(rawPath)
	ext := filepath.Ext(base)
	name := strings.TrimSuffix(base, ext)

	if m := triviaTVEpisodeRe.FindStringIndex(name); m != nil {
		isTV = true
		name = strings.TrimSpace(name[:m[0]])
	}
	parent := filepath.Base(filepath.Dir(rawPath))
	if triviaSeasonDirRe.MatchString(parent) {
		isTV = true
		grandparent := filepath.Base(filepath.Dir(filepath.Dir(rawPath)))
		if grandparent != "" && grandparent != "." && grandparent != string(filepath.Separator) {
			name = grandparent
		}
	}

	if ym := triviaYearRe.FindStringSubmatch(name); len(ym) == 2 {
		if y, err := strconv.Atoi(ym[1]); err == nil {
			year = y
		}
	}
	title = strings.TrimSpace(name)
	return title, year, isTV
}

// computeObscurity scores a title from 0 (well-known/mainstream) to 100 (obscure),
// then maps it to easy/medium/hard and 75-140 points.
func computeObscurity(title string, year int, isTV bool, occurrences int, ffprobeJSON string) (difficulty string, obscurity int, points int) {
	score := 45

	if isTV {
		switch {
		case occurrences >= 40:
			score -= 25
		case occurrences >= 20:
			score -= 15
		case occurrences >= 8:
			score += 0
		default:
			score += 22
		}
	} else {
		switch {
		case year >= 2015:
			score -= 18
		case year >= 2000:
			score -= 10
		case year >= 1990:
			score += 5
		case year > 0 && year < 1980:
			score += 28
		case year > 0 && year < 1990:
			score += 18
		}
	}

	if triviaFranchiseRe.MatchString(title) {
		score -= 10
	}
	if len(title) > 28 {
		score += 10
	} else if len(title) <= 12 {
		score -= 5
	}

	if strings.TrimSpace(ffprobeJSON) != "" {
		var parsed struct {
			Streams []struct {
				CodecType string            `json:"codec_type"`
				Width     int               `json:"width"`
				Height    int               `json:"height"`
				Tags      map[string]string `json:"tags"`
			} `json:"streams"`
		}
		if err := json.Unmarshal([]byte(ffprobeJSON), &parsed); err == nil {
			checkedAudio := false
			for _, st := range parsed.Streams {
				if st.CodecType == "video" {
					if st.Width >= 3800 {
						score -= 12
					} else if st.Height > 0 && st.Height < 700 {
						score += 15
					}
				} else if st.CodecType == "audio" && !checkedAudio {
					checkedAudio = true
					lang := strings.ToLower(strings.TrimSpace(st.Tags["language"]))
					if lang != "" && lang != "eng" && lang != "en" && lang != "und" {
						score += 15
					}
				}
			}
		}
	}

	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}

	switch {
	case score < 35:
		difficulty = "easy"
	case score < 65:
		difficulty = "medium"
	default:
		difficulty = "hard"
	}
	points = 75 + int(math.Round(float64(score)*0.65)) // 75..140 pts (~100 avg)
	return difficulty, score, points
}

func targetDistribution(mode string) map[string]int {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "easy":
		return map[string]int{"easy": 7, "medium": 2, "hard": 1}
	case "hard":
		return map[string]int{"easy": 1, "medium": 2, "hard": 7}
	default:
		return map[string]int{"easy": 3, "medium": 4, "hard": 3}
	}
}

func (s *Server) handleGetTriviaRound(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "database unavailable"})
		return
	}
	mode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("difficulty")))
	if mode != "easy" && mode != "hard" {
		mode = "medium"
	}

	candidates, allPaths, err := s.store.ListTriviaData()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	titleCounts := make(map[string]int)
	movieTitles := make(map[string]string)
	tvTitles := make(map[string]string)
	for _, p := range allPaths {
		t, _, isTV := parseTriviaTitle(p)
		if t == "" {
			continue
		}
		key := strings.ToLower(t)
		titleCounts[key]++
		if isTV {
			tvTitles[key] = t
		} else {
			movieTitles[key] = t
		}
	}

	type readyItem struct {
		jobID     string
		title     string
		key       string
		isTV      bool
		obscurity int
		points    int
		diff      string
	}
	byDiff := map[string][]readyItem{}
	for _, c := range candidates {
		_, afterPath := preview.PreviewPaths(s.cfg.ConfigDir, c.JobID)
		if info, serr := os.Stat(afterPath); serr != nil || info.IsDir() || info.Size() == 0 {
			continue
		}
		t, y, isTV := parseTriviaTitle(c.FilePath)
		if t == "" {
			continue
		}
		key := strings.ToLower(t)
		diff, obs, pts := computeObscurity(t, y, isTV, titleCounts[key], c.FFprobeJSON)
		byDiff[diff] = append(byDiff[diff], readyItem{
			jobID:     c.JobID,
			title:     t,
			key:       key,
			isTV:      isTV,
			obscurity: obs,
			points:    pts,
			diff:      diff,
		})
	}
	for k := range byDiff {
		list := byDiff[k]
		rand.Shuffle(len(list), func(i, j int) { list[i], list[j] = list[j], list[i] })
		byDiff[k] = list
	}

	var moviePool, tvPool, allPool []string
	for _, t := range movieTitles {
		moviePool = append(moviePool, t)
		allPool = append(allPool, t)
	}
	for _, t := range tvTitles {
		tvPool = append(tvPool, t)
		allPool = append(allPool, t)
	}

	usedTitles := make(map[string]bool)
	questions := make([]triviaQuestion, 0, 10)
	totalPossible := 0

	buildQuestion := func(item readyItem) (triviaQuestion, bool) {
		if usedTitles[item.key] {
			return triviaQuestion{}, false
		}
		pool := moviePool
		if item.isTV {
			pool = tvPool
		}
		if len(pool) < 4 {
			pool = allPool
		}
		if len(pool) < 4 {
			return triviaQuestion{}, false
		}
		perm := rand.Perm(len(pool))
		distractors := make([]string, 0, 3)
		for _, idx := range perm {
			cand := pool[idx]
			if strings.EqualFold(cand, item.title) {
				continue
			}
			distractors = append(distractors, cand)
			if len(distractors) == 3 {
				break
			}
		}
		if len(distractors) < 3 {
			return triviaQuestion{}, false
		}
		options := append([]string{item.title}, distractors...)
		rand.Shuffle(len(options), func(i, j int) { options[i], options[j] = options[j], options[i] })
		correctIdx := 0
		for i, opt := range options {
			if opt == item.title {
				correctIdx = i
				break
			}
		}
		kind := "Movie"
		if item.isTV {
			kind = "TV Show"
		}
		usedTitles[item.key] = true
		return triviaQuestion{
			JobID:        item.jobID,
			ImageURL:     "/api/jobs/" + item.jobID + "/preview/after",
			Title:        item.title,
			Options:      options,
			CorrectIndex: correctIdx,
			Difficulty:   item.diff,
			Obscurity:    item.obscurity,
			Points:       item.points,
			Kind:         kind,
		}, true
	}

	quotas := targetDistribution(mode)
	tierOrder := []string{"medium", "easy", "hard"}
	if mode == "easy" {
		tierOrder = []string{"easy", "medium", "hard"}
	} else if mode == "hard" {
		tierOrder = []string{"hard", "medium", "easy"}
	}

	for _, tier := range tierOrder {
		want := quotas[tier]
		picked := 0
		for _, item := range byDiff[tier] {
			if picked >= want || len(questions) >= 10 {
				break
			}
			if q, ok := buildQuestion(item); ok {
				questions = append(questions, q)
				totalPossible += q.Points
				picked++
			}
		}
	}

	// Backfill up to 10 from any remaining tiers if a bucket was short.
	if len(questions) < 10 {
		for _, tier := range tierOrder {
			for _, item := range byDiff[tier] {
				if len(questions) >= 10 {
					break
				}
				if q, ok := buildQuestion(item); ok {
					questions = append(questions, q)
					totalPossible += q.Points
				}
			}
		}
	}

	rand.Shuffle(len(questions), func(i, j int) { questions[i], questions[j] = questions[j], questions[i] })

	writeJSON(w, http.StatusOK, map[string]any{
		"difficulty":            mode,
		"questions":             questions,
		"total_possible_points": totalPossible,
	})
}
