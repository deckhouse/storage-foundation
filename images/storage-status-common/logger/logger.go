/*
Copyright 2025 Flant JSC

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package logger

import (
	"fmt"
	"strconv"

	"github.com/go-logr/logr"
	"k8s.io/klog/v2/textlogger"
)

const (
	ErrorLevel   Verbosity = "0"
	WarningLevel Verbosity = "1"
	InfoLevel    Verbosity = "2"
	DebugLevel   Verbosity = "3"
	TraceLevel   Verbosity = "4"
)

const (
	warnLvl = iota + 1
	infoLvl
	debugLvl
	traceLvl
)

type (
	Verbosity string
)

type Logger struct {
	log logr.Logger
}

// NewLogger creates a new Logger instance with the specified verbosity level.
// The level parameter determines the minimum log level that will be displayed.
// Returns an error if the verbosity level is invalid.
func NewLogger(level Verbosity) (Logger, error) {
	v, err := strconv.Atoi(string(level))
	if err != nil {
		return Logger{}, err
	}

	log := textlogger.NewLogger(textlogger.NewConfig(textlogger.Verbosity(v))).WithCallDepth(1)

	return Logger{log: log}, nil
}

// NewLoggerWrap creates a new Logger instance by wrapping an existing logr.Logger.
// This is useful when you already have a logr.Logger instance and want to use it with this Logger type.
func NewLoggerWrap(log logr.Logger) Logger {
	return Logger{log: log}
}

// WithName creates a new Logger instance with an additional name component.
// The name is used to identify the source of log messages.
func (l Logger) WithName(name string) Logger {
	return NewLoggerWrap(l.GetLogger().WithName(name))
}

// WithValues creates a new Logger instance with additional key-value pairs.
// These key-value pairs will be included in all subsequent log messages from this logger.
func (l Logger) WithValues(keysAndValues ...any) Logger {
	return NewLoggerWrap(l.GetLogger().WithValues(keysAndValues...))
}

// GetLogger returns the underlying logr.Logger instance.
// This allows access to the raw logr.Logger for advanced usage scenarios.
func (l Logger) GetLogger() logr.Logger {
	return l.log
}

// Error logs an error message with the given error and additional key-value pairs.
// This is the highest priority log level and should be used for critical errors.
func (l Logger) Error(err error, message string, keysAndValues ...any) {
	l.log.Error(err, fmt.Sprintf("ERROR %s", message), keysAndValues...)
}

// Warning logs a warning message with additional key-value pairs.
// This is used for potentially harmful situations that should be noted.
func (l Logger) Warning(message string, keysAndValues ...any) {
	l.log.V(warnLvl).Info(fmt.Sprintf("WARNING %s", message), keysAndValues...)
}

// Info logs an informational message with additional key-value pairs.
// This is used for general information about program execution.
func (l Logger) Info(message string, keysAndValues ...any) {
	l.log.V(infoLvl).Info(fmt.Sprintf("INFO %s", message), keysAndValues...)
}

// Debug logs a debug message with additional key-value pairs.
// This is used for detailed information that is typically only of interest when diagnosing problems.
func (l Logger) Debug(message string, keysAndValues ...any) {
	l.log.V(debugLvl).Info(fmt.Sprintf("DEBUG %s", message), keysAndValues...)
}

// Trace logs a trace message with additional key-value pairs.
// This is the most verbose log level and is used for very detailed information about program execution.
func (l Logger) Trace(message string, keysAndValues ...any) {
	l.log.V(traceLvl).Info(fmt.Sprintf("TRACE %s", message), keysAndValues...)
}
