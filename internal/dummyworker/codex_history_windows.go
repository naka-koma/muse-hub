package dummyworker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"

	"github.com/nakakoma/muse-hub/internal/asyncjobs"
)

func ReadCodexHistory(ctx context.Context, binary, profile, id string) (asyncjobs.SessionHistory, error) {
	if !threadUUID.MatchString(id) {
		return asyncjobs.SessionHistory{}, asyncjobs.ErrSummaryHistory
	}
	history, err := withCodexRPC(ctx, binary, profile, 4*1024*1024, func(send *json.Encoder, replies *bufio.Scanner) (asyncjobs.SessionHistory, error) {
		if err := send.Encode(map[string]any{"id": 2, "method": "thread/read", "params": map[string]any{
			"threadId": id, "includeTurns": true,
		}}); err != nil {
			return asyncjobs.SessionHistory{}, asyncjobs.ErrSummaryHistory
		}
		data, err := codexReply(replies, 2)
		if err != nil {
			if errors.Is(replies.Err(), bufio.ErrTooLong) {
				return asyncjobs.SessionHistory{}, asyncjobs.ErrSummaryHistorySize
			}
			return asyncjobs.SessionHistory{}, asyncjobs.ErrSummaryHistory
		}
		return parseCodexHistory(data, id)
	})
	if err != nil && !errors.Is(err, asyncjobs.ErrSummaryHistorySize) && !errors.Is(err, asyncjobs.ErrSummaryEmpty) {
		return asyncjobs.SessionHistory{}, asyncjobs.ErrSummaryHistory
	}
	return history, err
}
