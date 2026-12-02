// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package app

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

const maxLogBytes = 1024 * 1024 // 1 MiB cap on persisted log file

var secretRedactionPatterns = []*regexp.Regexp{
	regexp.MustCompile(`AIza[0-9A-Za-z\-_]{20,}`),
	regexp.MustCompile(`ya29\.[0-9A-Za-z\-_]+`),
	regexp.MustCompile(`(?i)(Bearer\s+)[0-9A-Za-z\-._~+/]+=*`),
	regexp.MustCompile(`(?i)([?&](?:key|api_key|token|access_token)=)[^&\s"']+`),
}

func redactSecrets(msg string) string {
	out := msg
	for i, re := range secretRedactionPatterns {
		if i >= 2 {
			out = re.ReplaceAllString(out, "${1}[REDACTED]")
		} else {
			out = re.ReplaceAllString(out, "[REDACTED]")
		}
	}
	return out
}

// Logger writes diagnostic messages to stderr and a capped log file in DataDir.
// Callers must never pass API keys, OAuth tokens, or secrets into Logger methods.
type Logger struct {
	mu      sync.Mutex
	logPath string
}

// NewLogger creates a Logger backed by stderr and optional DataDir/speedgrapher.log.
func NewLogger(dataDir string) *Logger {
	var logPath string
	if dataDir != "" {
		if err := os.MkdirAll(dataDir, 0700); err == nil {
			logPath = filepath.Join(dataDir, "speedgrapher.log")
		}
	}
	return &Logger{logPath: logPath}
}

// Errorf logs an error message to stderr and the capped log file.
func (l *Logger) Errorf(format string, args ...any) {
	l.write("ERROR", fmt.Sprintf(format, args...))
}

// Warnf logs a warning message to stderr and the capped log file.
func (l *Logger) Warnf(format string, args ...any) {
	l.write("WARN", fmt.Sprintf(format, args...))
}

func (l *Logger) write(level, msg string) {
	safeMsg := redactSecrets(msg)
	line := fmt.Sprintf("%s [%s] [speedgrapher] %s\n", time.Now().UTC().Format(time.RFC3339), level, safeMsg)
	_, _ = fmt.Fprint(os.Stderr, line)

	if l == nil || l.logPath == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	if info, err := os.Stat(l.logPath); err == nil && info.Size() >= maxLogBytes {
		_ = os.Rename(l.logPath, l.logPath+".1")
	}
	f, err := os.OpenFile(l.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(line)
	_ = f.Close()
}
