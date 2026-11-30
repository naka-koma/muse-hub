package modelcatalog

import (
	"context"
	"regexp"
	"sync"
	"time"
)

type Model struct {
	ID      string `json:"id"`
	Label   string `json:"label,omitempty"`
	Default bool   `json:"default,omitempty"`
}

var modelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/+@-]{0,191}$`)

func ValidID(id string) bool { return modelID.MatchString(id) }

// Cached shares a recent successful catalog between discovery and job validation.
func Cached(fetch func(context.Context) ([]Model, error)) func(context.Context) ([]Model, error) {
	var mu sync.Mutex
	var models []Model
	var expires time.Time
	return func(ctx context.Context) ([]Model, error) {
		mu.Lock()
		if time.Now().Before(expires) {
			recent := models
			mu.Unlock()
			return recent, nil
		}
		mu.Unlock()
		fresh, err := fetch(ctx)
		if err != nil {
			return nil, err
		}
		available := make([]Model, 0, len(fresh))
		for _, model := range fresh {
			if ValidID(model.ID) {
				available = append(available, model)
			}
		}
		mu.Lock()
		models, expires = available, time.Now().Add(time.Minute)
		mu.Unlock()
		return available, nil
	}
}
