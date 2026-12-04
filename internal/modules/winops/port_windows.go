//go:build windows

package winops

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/florune/anvil-mcp/internal/mcpkit"
)

const winCmdTimeout = 10 * time.Second

const psProcessLookupScript = `
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$idSet = [System.Collections.Generic.HashSet[int]]::new()
foreach ($tok in ($env:ANVIL_PIDS -split ',')) {
  if ($tok -match '^\d+$') { [void]$idSet.Add([int]$tok) }
}
if ($idSet.Count -eq 0) { '[]'; exit 0 }
$procs = @(Get-CimInstance Win32_Process -ErrorAction SilentlyContinue | Where-Object { $idSet.Contains([int]$_.ProcessId) } | Select-Object ProcessId, Name, CommandLine)
if ($procs.Count -eq 0) { '[]' } else { ConvertTo-Json -InputObject $procs -Compress }
`

type procInfo struct {
	Name        string
	CommandLine string
}

func inspectPorts(ctx context.Context, portFilter int, proto string, limit int) (*portInspectOutput, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, winCmdTimeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, "netstat", "-ano")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("netstat -ano failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}

	entries := parseNetstatOutput(stdout.String(), portFilter, proto)
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Port != entries[j].Port {
			return entries[i].Port < entries[j].Port
		}
		if entries[i].Protocol != entries[j].Protocol {
			return entries[i].Protocol < entries[j].Protocol
		}
		if entries[i].LocalAddr != entries[j].LocalAddr {
			return entries[i].LocalAddr < entries[j].LocalAddr
		}
		return entries[i].PID < entries[j].PID
	})

	truncated := false
	if len(entries) > limit {
		entries = entries[:limit]
		truncated = true
	}

	pidSet := make(map[int]struct{}, len(entries))
	pids := make([]int, 0, len(entries))
	for _, e := range entries {
		if e.PID > 0 {
			if _, ok := pidSet[e.PID]; !ok {
				pidSet[e.PID] = struct{}{}
				pids = append(pids, e.PID)
			}
		}
	}

	if len(pids) > 0 {
		procMap := resolveProcessInfo(ctx, pids)
		for i := range entries {
			if info, ok := procMap[entries[i].PID]; ok {
				entries[i].ProcessName = info.Name
				entries[i].CommandLine = mcpkit.TruncateEllipsis(info.CommandLine, 300)
			}
		}
	}

	if entries == nil {
		entries = []portEntry{}
	}
	return &portInspectOutput{
		Protocol:   proto,
		PortFilter: portFilter,
		Count:      len(entries),
		Truncated:  truncated,
		Entries:    entries,
	}, nil
}

func resolveProcessInfo(ctx context.Context, pids []int) map[int]procInfo {
	result := make(map[int]procInfo, len(pids))

	if cimMap, err := queryProcessesCIM(ctx, pids); err == nil {
		for k, v := range cimMap {
			result[k] = v
		}
	}

	// Fallback to tasklist if any PIDs remain unresolved.
	missing := false
	for _, pid := range pids {
		if _, ok := result[pid]; !ok {
			missing = true
			break
		}
	}
	if missing {
		if tlMap, err := queryProcessesTasklist(ctx); err == nil {
			for _, pid := range pids {
				if _, ok := result[pid]; !ok {
					if name, exists := tlMap[pid]; exists {
						result[pid] = procInfo{Name: name}
					}
				}
			}
		}
	}
	return result
}

func queryProcessesCIM(ctx context.Context, pids []int) (map[int]procInfo, error) {
	pidStrs := make([]string, 0, len(pids))
	for _, pid := range pids {
		if pid > 0 {
			pidStrs = append(pidStrs, strconv.Itoa(pid))
		}
	}
	if len(pidStrs) == 0 {
		return nil, nil
	}

	cmdCtx, cancel := context.WithTimeout(ctx, winCmdTimeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", psProcessLookupScript)
	cmd.Env = append(os.Environ(), "ANVIL_PIDS="+strings.Join(pidStrs, ","))

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("powershell CIM query failed: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}

	raw := bytes.TrimSpace(bytes.TrimPrefix(stdout.Bytes(), []byte{0xEF, 0xBB, 0xBF}))
	if len(raw) == 0 {
		return nil, nil
	}

	type cimRow struct {
		ProcessId   int    `json:"ProcessId"`
		Name        string `json:"Name"`
		CommandLine string `json:"CommandLine"`
	}

	var rows []cimRow
	if raw[0] == '[' {
		if err := json.Unmarshal(raw, &rows); err != nil {
			return nil, err
		}
	} else {
		var single cimRow
		if err := json.Unmarshal(raw, &single); err != nil {
			return nil, err
		}
		rows = []cimRow{single}
	}

	out := make(map[int]procInfo, len(rows))
	for _, r := range rows {
		out[r.ProcessId] = procInfo{
			Name:        r.Name,
			CommandLine: r.CommandLine,
		}
	}
	return out, nil
}

func queryProcessesTasklist(ctx context.Context) (map[int]string, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, winCmdTimeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, "tasklist", "/FO", "CSV", "/NH")
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, err
	}

	r := csv.NewReader(&stdout)
	r.FieldsPerRecord = -1
	out := make(map[int]string)
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || len(rec) < 2 {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(rec[1]))
		if err != nil {
			continue
		}
		out[pid] = strings.TrimSpace(rec[0])
	}
	return out, nil
}
