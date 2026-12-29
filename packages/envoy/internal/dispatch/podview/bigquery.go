package podview

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func (r *Reader) readTurns(ctx context.Context, ids []string) (map[string]*time.Time, error) {
	query := "SELECT session_id, UNIX_MICROS(MAX(event_time)) FROM `" + r.cfg.CallsTable + "` " +
		"WHERE event_time >= TIMESTAMP_SUB(CURRENT_TIMESTAMP(), INTERVAL " +
		strconv.Itoa(int(TurnsLookback/time.Hour)) + " HOUR) AND session_id IN UNNEST(@ids) GROUP BY session_id"
	rows, err := r.bigQuery(ctx, tableProject(r.cfg.CallsTable), query, ids)
	if err != nil {
		return nil, err
	}
	turns := make(map[string]*time.Time, len(rows))
	for _, row := range rows {
		micros, err := strconv.ParseInt(row[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("decode a last model call: %w", err)
		}
		at := time.UnixMicro(micros).UTC()
		turns[row[0]] = &at
	}
	return turns, nil
}

func (r *Reader) readSpend(ctx context.Context, ids []string) (map[string]float64, error) {
	query := "SELECT root_session_id, SUM(usd) FROM `" + r.cfg.SpendTable + "` " +
		"WHERE root_session_id IN UNNEST(@ids) GROUP BY root_session_id"
	rows, err := r.bigQuery(ctx, tableProject(r.cfg.SpendTable), query, ids)
	if err != nil {
		return nil, err
	}
	spend := make(map[string]float64, len(rows))
	for _, row := range rows {
		usd, err := strconv.ParseFloat(row[1], 64)
		if err != nil {
			return nil, fmt.Errorf("decode a session's spend: %w", err)
		}
		if math.IsNaN(usd) || math.IsInf(usd, 0) {
			return nil, fmt.Errorf("decode a session's spend: nonfinite sum %q", row[1])
		}
		spend[row[0]] = usd
	}
	return spend, nil
}

// tableProject is the project a table's name begins with, which its read's job runs in: a reader
// of the table then needs bigquery.jobs.create in that project, and the job's bytes bill there.
func tableProject(table string) string {
	project, _, _ := strings.Cut(table, ".")
	return project
}

// bigQueryAnswer is the part of jobs.query's and jobs.getQueryResults' answer a read uses. BigQuery
// writes schema on a job that finished; a finished answer with none is no result.
type bigQueryAnswer struct {
	JobComplete  bool `json:"jobComplete"`
	JobReference struct {
		ProjectID string `json:"projectId"`
		JobID     string `json:"jobId"`
		Location  string `json:"location"`
	} `json:"jobReference"`
	Schema    json.RawMessage `json:"schema"`
	PageToken string          `json:"pageToken"`
	Rows      []struct {
		F []struct {
			V *string `json:"v"`
		} `json:"f"`
	} `json:"rows"`
}

func (r *Reader) bigQuery(ctx context.Context, project, query string, ids []string) ([][2]string, error) {
	values := make([]map[string]string, len(ids))
	for index, id := range ids {
		values[index] = map[string]string{"value": id}
	}
	request := map[string]any{
		"query":         query,
		"useLegacySql":  false,
		"parameterMode": "NAMED",
		"queryParameters": []any{map[string]any{
			"name":           "ids",
			"parameterType":  map[string]any{"type": "ARRAY", "arrayType": map[string]string{"type": "STRING"}},
			"parameterValue": map[string]any{"arrayValues": values},
		}},
		"timeoutMs":  10_000,
		"maxResults": 10_000,
	}
	body, err := json.Marshal(request)
	if err != nil {
		return nil, fmt.Errorf("write the query: %w", err)
	}
	var answer bigQueryAnswer
	if err := r.bigQueryCall(ctx, http.MethodPost, r.cfg.BigQueryAPI+"/bigquery/v2/projects/"+url.PathEscape(project)+"/queries", body, &answer); err != nil {
		return nil, err
	}
	job := answer.JobReference
	if job.JobID == "" {
		return nil, fmt.Errorf("query: BigQuery answered a job with no id")
	}
	results := func(pageToken string) error {
		parameters := url.Values{"location": {job.Location}, "timeoutMs": {"10000"}, "maxResults": {"10000"}}
		if pageToken != "" {
			parameters.Set("pageToken", pageToken)
		}
		answer = bigQueryAnswer{}
		return r.bigQueryCall(ctx, http.MethodGet, r.cfg.BigQueryAPI+"/bigquery/v2/projects/"+url.PathEscape(job.ProjectID)+
			"/queries/"+url.PathEscape(job.JobID)+"?"+parameters.Encode(), nil, &answer)
	}
	for !answer.JobComplete {
		if err := results(""); err != nil {
			return nil, err
		}
	}
	var rows [][2]string
	for {
		if len(answer.Schema) == 0 || string(answer.Schema) == "null" {
			return nil, fmt.Errorf("query: BigQuery answered a finished job with no schema, so no result")
		}
		for _, row := range answer.Rows {
			if len(row.F) != 2 {
				return nil, fmt.Errorf("query: a row has %d cells, want 2", len(row.F))
			}
			if row.F[0].V == nil || row.F[1].V == nil {
				continue
			}
			rows = append(rows, [2]string{*row.F[0].V, *row.F[1].V})
		}
		if answer.PageToken == "" {
			return rows, nil
		}
		if err := results(answer.PageToken); err != nil {
			return nil, err
		}
	}
}

func (r *Reader) bigQueryCall(ctx context.Context, method, endpoint string, body []byte, answer *bigQueryAnswer) error {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return fmt.Errorf("build the query: %w", err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := r.client.Do(request)
	if err != nil {
		return fmt.Errorf("query BigQuery: %w", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("read BigQuery's answer: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("query BigQuery: %s: %s", response.Status, shorten(data))
	}
	if err := json.Unmarshal(data, answer); err != nil {
		return fmt.Errorf("decode BigQuery's answer: %w", err)
	}
	return nil
}
