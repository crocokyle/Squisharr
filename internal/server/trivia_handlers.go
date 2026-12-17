package server

import (
	"encoding/json"
	"image/jpeg"
	"math"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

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
	triviaTVEpisodeRe     = regexp.MustCompile(`(?i)\s*[-._ ]+S\d{1,3}E\d{1,3}.*$`)
	triviaYearRe          = regexp.MustCompile(`\((\d{4})\)`)
	triviaSeasonDirRe     = regexp.MustCompile(`(?i)^season\s*\d+$`)
	triviaFranchiseRe     = regexp.MustCompile(`(?i)\b(part\s+[ivx\d]+|chapter\s+\d+|vol\.?\s*\d+|[2-9]|ii|iii|iv)\b`)
	screenshotObsCache    sync.Map // jobID -> int
)

// rateScreenshotObscurity inspects brightness, contrast, and edge detail of a JPEG frame
// and returns a 0 (very clear/distinct) to 100 (dark/flat/abstract/hard) obscurity score.
func rateScreenshotObscurity(jobID, jpegPath string) int {
	if jobID != "" {
		if v, ok := screenshotObsCache.Load(jobID); ok {
			if n, ok2 := v.(int); ok2 {
				return n
			}
		}
	}
	f, err := os.Open(jpegPath)
	if err != nil {
		return 50
	}
	defer f.Close()

	img, err := jpeg.Decode(f)
	if err != nil {
		return 50
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 16 || h < 16 {
		return 50
	}

	stepX := max(1, w/160)
	stepY := max(1, h/90)

	var count float64
	var sumLuma, sumLumaSq, sumEdge float64

	lumaAt := func(x, y int) float64 {
		r, g, bl, _ := img.At(x, y).RGBA()
		// Convert 16-bit RGBA to 0..255 Rec.709 luminance.
		return (0.2126*float64(r) + 0.7152*float64(g) + 0.0722*float64(bl)) / 257.0
	}

	for y := b.Min.Y; y < b.Max.Y-stepY; y += stepY {
		for x := b.Min.X; x < b.Max.X-stepX; x += stepX {
			l := lumaAt(x, y)
			lr := lumaAt(x+stepX, y)
			ld := lumaAt(x, y+stepY)
			sumLuma += l
			sumLumaSq += l * l
			sumEdge += math.Abs(l-lr) + math.Abs(l-ld)
			count++
		}
	}
	if count == 0 {
		return 50
	}

	meanLuma := sumLuma / count
	variance := max(0, (sumLumaSq/count)-(meanLuma*meanLuma))
	stdDev := math.Sqrt(variance)
	meanEdge := sumEdge / (count * 2.0)

	score := 40
	// Darkness / blown-out brightness makes frames harder to identify.
	switch {
	case meanLuma < 30:
		score += 28
	case meanLuma < 55:
		score += 15
	case meanLuma > 225:
		score += 15
	case meanLuma >= 80 && meanLuma <= 185:
		score -= 8
	}

	// Flat/low-contrast scenes (fog, silhouettes, solid walls) are more obscure.
	switch {
	case stdDev < 22:
		score += 18
	case stdDev < 38:
		score += 8
	case stdDev >= 55:
		score -= 8
	}

	// Low edge detail means blurry, abstract, or empty frames.
	switch {
	case meanEdge < 6:
		score += 20
	case meanEdge < 11:
		score += 8
	case meanEdge >= 18:
		score -= 10
	}

	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	if jobID != "" {
		screenshotObsCache.Store(jobID, score)
	}
	return score
}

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

const minTriviaQuestions = 10

func (s *Server) countReadyTriviaTitles() (int, error) {
	candidates, _, err := s.store.ListTriviaData()
	if err != nil {
		return 0, err
	}
	seen := make(map[string]bool)
	for _, c := range candidates {
		t, _, _ := parseTriviaTitle(c.FilePath)
		if t == "" {
			continue
		}
		key := strings.ToLower(t)
		if seen[key] {
			continue
		}
		_, afterPath := preview.PreviewPaths(s.cfg.ConfigDir, c.JobID)
		if info, serr := os.Stat(afterPath); serr != nil || info.IsDir() || info.Size() == 0 {
			continue
		}
		seen[key] = true
	}
	return len(seen), nil
}

func (s *Server) getTriviaHighScores() map[string]int {
	scores := map[string]int{
		"overall": 0,
		"easy":    0,
		"medium":  0,
		"hard":    0,
	}
	if s.store == nil {
		return scores
	}
	for k, settingKey := range map[string]string{
		"overall": "trivia_high_score",
		"easy":    "trivia_high_score_easy",
		"medium":  "trivia_high_score_medium",
		"hard":    "trivia_high_score_hard",
	} {
		if raw, err := s.store.GetAppSetting(settingKey); err == nil && raw != "" {
			if n, err := strconv.Atoi(strings.TrimSpace(raw)); err == nil && n > 0 {
				scores[k] = n
			}
		}
	}
	return scores
}

func (s *Server) handleGetTriviaStatus(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "database unavailable"})
		return
	}
	readyCount, err := s.countReadyTriviaTitles()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	highScores := s.getTriviaHighScores()
	writeJSON(w, http.StatusOK, map[string]any{
		"unlocked":       readyCount >= minTriviaQuestions,
		"ready_count":    readyCount,
		"required_count": minTriviaQuestions,
		"high_score":     highScores["overall"],
		"high_scores":    highScores,
	})
}

func (s *Server) handleSubmitTriviaHighScore(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "database unavailable"})
		return
	}
	var req struct {
		Score      int    `json:"score"`
		Difficulty string `json:"difficulty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid request body"})
		return
	}
	if req.Score < 0 {
		req.Score = 0
	}
	diff := strings.ToLower(strings.TrimSpace(req.Difficulty))
	if diff != "easy" && diff != "hard" {
		diff = "medium"
	}
	scores := s.getTriviaHighScores()
	isNewOverall := req.Score > scores["overall"]
	if isNewOverall {
		_ = s.store.SetAppSetting("trivia_high_score", strconv.Itoa(req.Score))
		scores["overall"] = req.Score
	}
	if req.Score > scores[diff] {
		_ = s.store.SetAppSetting("trivia_high_score_"+diff, strconv.Itoa(req.Score))
		scores[diff] = req.Score
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"high_score":    scores["overall"],
		"high_scores":   scores,
		"is_new_record": isNewOverall,
	})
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
	gameMode := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("mode")))
	if gameMode != "classic" {
		gameMode = "high_score"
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

	// Shuffle candidates before sampling screenshots so we analyze a diverse sample quickly.
	rand.Shuffle(len(candidates), func(i, j int) { candidates[i], candidates[j] = candidates[j], candidates[i] })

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
	seenSampleTitles := make(map[string]bool)
	maxAnalyzed := 45
	if gameMode == "high_score" {
		maxAnalyzed = 500
	}
	analyzed := 0
	for _, c := range candidates {
		if analyzed >= maxAnalyzed {
			break
		}
		_, afterPath := preview.PreviewPaths(s.cfg.ConfigDir, c.JobID)
		if info, serr := os.Stat(afterPath); serr != nil || info.IsDir() || info.Size() == 0 {
			continue
		}
		t, y, isTV := parseTriviaTitle(c.FilePath)
		if t == "" {
			continue
		}
		key := strings.ToLower(t)
		if seenSampleTitles[key] {
			continue
		}
		seenSampleTitles[key] = true
		analyzed++

		_, titleObs, _ := computeObscurity(t, y, isTV, titleCounts[key], c.FFprobeJSON)
		shotObs := rateScreenshotObscurity(c.JobID, afterPath)
		combinedObs := int(math.Round(float64(titleObs)*0.55 + float64(shotObs)*0.45))
		if combinedObs < 0 {
			combinedObs = 0
		}
		if combinedObs > 100 {
			combinedObs = 100
		}
		diff := "medium"
		switch {
		case combinedObs < 38:
			diff = "easy"
		case combinedObs >= 63:
			diff = "hard"
		}
		pts := 75 + int(math.Round(float64(combinedObs)*0.65))
		byDiff[diff] = append(byDiff[diff], readyItem{
			jobID:     c.JobID,
			title:     t,
			key:       key,
			isTV:      isTV,
			obscurity: combinedObs,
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

	if gameMode == "high_score" {
		for _, tier := range tierOrder {
			for _, item := range byDiff[tier] {
				if q, ok := buildQuestion(item); ok {
					questions = append(questions, q)
					totalPossible += q.Points
				}
			}
		}
	} else {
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
	}

	if len(questions) < minTriviaQuestions {
		writeJSON(w, http.StatusOK, map[string]any{
			"unlocked":              false,
			"ready_count":           len(seenSampleTitles),
			"required_count":        minTriviaQuestions,
			"mode":                  gameMode,
			"difficulty":            mode,
			"questions":             []triviaQuestion{},
			"total_possible_points": 0,
		})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"unlocked":              true,
		"ready_count":           len(seenSampleTitles),
		"required_count":        minTriviaQuestions,
		"mode":                  gameMode,
		"difficulty":            mode,
		"questions":             questions,
		"total_possible_points": totalPossible,
	})
}
