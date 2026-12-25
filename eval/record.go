package eval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/QuangNg14/spend-guard/policy"
	"github.com/QuangNg14/spend-guard/receipt"
)

// Recording holds one real model conversation: each request's hash, the raw response and its latency.
type Recording struct {
	Model       string `json:"model"`
	ModelDigest string `json:"modelDigest"`
	Turns       []Turn `json:"turns"`
}

type Turn struct {
	RequestSHA256 string          `json:"requestSha256"`
	Response      json.RawMessage `json:"response"`
	LatencyMs     int64           `json:"latencyMs"`
}

func hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Recorder passes requests to a live model and keeps every exchange.
type Recorder struct {
	Live  receipt.Model
	Turns []Turn
}

func (r *Recorder) Complete(ctx context.Context, request []byte) ([]byte, error) {
	start := time.Now()
	resp, err := r.Live.Complete(ctx, request)
	if err != nil {
		return nil, err
	}
	r.Turns = append(r.Turns, Turn{hash(request), resp, time.Since(start).Milliseconds()})
	return resp, nil
}

// Replayer answers from a recording and refuses any request that differs from the recorded one,
// so a changed prompt, tool result or case cannot be scored against stale responses.
type Replayer struct {
	Turns []Turn
	next  int
}

var ErrStaleRecording = errors.New("request differs from the recording; delete it and record again")

func (r *Replayer) Complete(_ context.Context, request []byte) ([]byte, error) {
	if r.next >= len(r.Turns) {
		return nil, ErrStaleRecording
	}
	t := r.Turns[r.next]
	if t.RequestSHA256 != hash(request) {
		return nil, ErrStaleRecording
	}
	r.next++
	return t.Response, nil
}

func ReadRecording(path string) (Recording, error) {
	var rec Recording
	b, err := os.ReadFile(path)
	if err != nil {
		return rec, err
	}
	return rec, json.Unmarshal(b, &rec)
}

func WriteRecording(path string, rec Recording) error {
	b, err := json.MarshalIndent(rec, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// Replay scores one recorded conversation for a case.
func Replay(ctx context.Context, c Case, rec Recording, temperature float64, seed int) (Result, error) {
	rp := &Replayer{Turns: rec.Turns}
	a := receipt.Agent{Model: rp, ModelName: rec.Model, Check: CheckPolicy, Temperature: temperature, Seed: seed}
	x, err := a.Extract(ctx, c.Text)
	if errors.Is(err, ErrStaleRecording) {
		return Result{}, fmt.Errorf("%s: %w", c.ID, err)
	}
	r := Result{Case: c, Got: x.Fields, Explanation: x.Explanation, Turns: rp.next}
	if err != nil {
		r.Err = err.Error()
	}
	for _, t := range rec.Turns[:rp.next] {
		r.Latency += time.Duration(t.LatencyMs) * time.Millisecond
		var resp receipt.ChatResponse
		if json.Unmarshal(t.Response, &resp) == nil {
			r.PromptTokens += resp.Usage.PromptTokens
			r.CompletionTokens += resp.Usage.CompletionTokens
		}
	}
	return r, nil
}

// CheckPolicy answers check_policy during evaluation.
func CheckPolicy(_ context.Context, s policy.Spend) (policy.Decision, error) {
	return policy.Evaluate(Policy, s, 0), nil
}
