package server

import (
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
	Points       int      `json:"points"`
	Kind         string   `json:"kind"`
}

var (
	triviaTVEpisodeRe = regexp.MustCompile(`(?i)\s*[-._ ]+S\d{1,3}E\d{1,3}.*$`)
	triviaYearRe      = regexp.MustCompile(`\((\d{4})\)`)
	triviaSeasonDirRe = regexp.MustCompile(`(?i)^season\s*\d+$`)
)

func parseTriviaTitle(rawPath string) (title string, year int, isTV bool) {
	base := filepath.Base(rawPath)
	ext := filepath.Ext(base)
	name := strings.TrimSuffix(base, ext)

	if m := triviaTVEpisodeRe.FindStringIndex(name); m != nil {
		isTV = true
		name = strings.TrimSpace(name[:m[0]])
	}
	// If parent directory is "Season X", use grandparent directory name as the show title.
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

func rateTriviaDifficulty(year int, isTV bool, occurrences int) (difficulty string, points int) {
	if isTV {
		switch {
		case occurrences >= 25:
			return "easy", 80
		case occurrences >= 10:
			return "medium", 100
		default:
			return "hard", 130
		}
	}
	switch {
	case year >= 2005:
		return "easy", 85
	case year >= 1990 || year == 0:
		return "medium", 100
	default:
		return "hard", 130
	}
}

func (s *Server) handleGetTriviaRound(w http.ResponseWriter, _ *http.Request) {
	if s.store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "database unavailable"})
		return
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
		jobID  string
		title  string
		key    string
		year   int
		isTV   bool
		points int
		diff   string
	}
	var ready []readyItem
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
		diff, pts := rateTriviaDifficulty(y, isTV, titleCounts[key])
		ready = append(ready, readyItem{
			jobID:  c.JobID,
			title:  t,
			key:    key,
			year:   y,
			isTV:   isTV,
			points: pts,
			diff:   diff,
		})
	}

	rand.Shuffle(len(ready), func(i, j int) { ready[i], ready[j] = ready[j], ready[i] })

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

	for _, item := range ready {
		if len(questions) >= 10 {
			break
		}
		if usedTitles[item.key] {
			continue
		}
		pool := moviePool
		if item.isTV {
			pool = tvPool
		}
		if len(pool) < 4 {
			pool = allPool
		}
		if len(pool) < 4 {
			continue
		}

		// Pick 3 unique distractors.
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
			continue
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
		totalPossible += item.points
		questions = append(questions, triviaQuestion{
			JobID:        item.jobID,
			ImageURL:     "/api/jobs/" + item.jobID + "/preview/after",
			Title:        item.title,
			Options:      options,
			CorrectIndex: correctIdx,
			Difficulty:   item.diff,
			Points:       item.points,
			Kind:         kind,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"questions":             questions,
		"total_possible_points": totalPossible,
	})
}
