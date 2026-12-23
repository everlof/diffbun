package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"time"
)

// batchKey names what a batch asked, kept beside the replies: the promptKey of each request, by its custom_id. Those ids
// only number the files, and a batch is collected later, perhaps after another commit or with other filters.
func batchKey(batchID string) string { return CacheKey(map[string]any{"batch": batchID}) }

// promptKey is the same as long as a file's own changes are, whatever else the change has.
func promptKey(j *AIJob) string { return CacheKey(map[string]any{"prompt": j.Prompt}) }

func runAIBatch(jobs []*AIJob, a *Args) error {
	batchID := a.AIBatchID
	asked := map[string]any{}
	if batchID == "" {
		requests := make([]any, 0, len(jobs))
		for _, j := range jobs {
			requests = append(requests, map[string]any{"custom_id": j.Key, "params": j.Params})
			asked[j.Key] = promptKey(j)
		}
		raw, e := anthropicRequest("POST", "/v1/messages/batches", map[string]any{"requests": requests}, false)
		if e != nil {
			return e
		}
		var reply map[string]any
		if e = json.Unmarshal(raw, &reply); e != nil {
			return e
		}
		batchID = asString(reply["id"])
		if batchID == "" {
			return fmt.Errorf("batch API returned no ID")
		}
		WriteCache(batchKey(batchID), asked, nil)
		fmt.Fprintf(aiLog(a), "AI scoring: batch %s started; Ctrl-C leaves it running, collect with --ai-batch-id %s\n", batchID, batchID)
	} else {
		asked = asMap(ReadCache(batchKey(batchID))["reply"])
	}
	path := "/v1/messages/batches/" + url.PathEscape(batchID)
	for {
		raw, e := anthropicRequest("GET", path, nil, false)
		if e != nil {
			return e
		}
		var batch map[string]any
		if e = json.Unmarshal(raw, &batch); e != nil {
			return e
		}
		status := asString(batch["processing_status"])
		counts := asMap(batch["request_counts"])
		fmt.Fprintf(aiLog(a), "AI scoring: batch %s, %d done, %d waiting\n", status, asInt(counts["succeeded"]), asInt(counts["processing"]))
		if status == "ended" {
			break
		}
		if status == "" {
			return fmt.Errorf("batch API returned no processing status")
		}
		time.Sleep(15 * time.Second)
	}
	raw, e := anthropicRequest("GET", path+"/results", nil, false)
	if e != nil {
		return e
	}
	byID, byPrompt := map[string]*AIJob{}, map[string]*AIJob{}
	for _, j := range jobs {
		byID[j.Key], byPrompt[promptKey(j)] = j, j
		j.Error = "batch result was missing"
	}
	if len(asked) > 0 {
		clear(byID)
		for id, key := range asked {
			if j := byPrompt[asString(key)]; j != nil {
				byID[id] = j
			}
		}
	}
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 64*1024), 32<<20)
	for scanner.Scan() {
		var result map[string]any
		if e = json.Unmarshal(scanner.Bytes(), &result); e != nil {
			return fmt.Errorf("invalid batch result: %w", e)
		}
		j := byID[asString(result["custom_id"])]
		if j == nil {
			continue
		}
		r := asMap(result["result"])
		if asString(r["type"]) != "succeeded" {
			j.Error = "batch request " + asString(r["type"])
			continue
		}
		j.Reply, j.Spent, e = readAIReply(asMap(r["message"]))
		if e != nil {
			j.Error = e.Error()
			continue
		}
		j.Error = ""
		WriteCache(j.Cache, j.Reply, j.Spent)
	}
	return scanner.Err()
}
