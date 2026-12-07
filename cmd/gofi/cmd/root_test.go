package cmd

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGetEnvOrDefault(t *testing.T) {
	tests := []struct {
		name         string
		envKey       string
		envValue     string
		defaultValue string
		expected     string
	}{
		{
			name:         "Environment variable set",
			envKey:       "TEST_ENV_VAR",
			envValue:     "test_value",
			defaultValue: "default",
			expected:     "test_value",
		},
		{
			name:         "Environment variable not set",
			envKey:       "TEST_ENV_VAR_NOT_SET",
			envValue:     "",
			defaultValue: "default",
			expected:     "default",
		},
		{
			name:         "Empty environment variable",
			envKey:       "TEST_ENV_EMPTY",
			envValue:     "",
			defaultValue: "default",
			expected:     "default",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// An empty value counts as "not set" for these helpers.
			t.Setenv(tt.envKey, tt.envValue)

			// Test the function
			result := getEnvOrDefault(tt.envKey, tt.defaultValue)
			if result != tt.expected {
				t.Errorf("getEnvOrDefault() = %v, want %v", result, tt.expected)
			}
		})
	}
}

func TestGetEnvIntOrDefault(t *testing.T) {
	tests := []struct {
		name         string
		envKey       string
		envValue     string
		defaultValue int
		expected     int
		expectWarn   bool
	}{
		{
			name:         "Valid integer",
			envKey:       "TEST_INT_VAR",
			envValue:     "42",
			defaultValue: 10,
			expected:     42,
			expectWarn:   false,
		},
		{
			name:         "Invalid integer",
			envKey:       "TEST_INT_INVALID",
			envValue:     "not_a_number",
			defaultValue: 10,
			expected:     10,
			expectWarn:   true,
		},
		{
			name:         "Environment variable not set",
			envKey:       "TEST_INT_NOT_SET",
			envValue:     "",
			defaultValue: 10,
			expected:     10,
			expectWarn:   false,
		},
		{
			name:         "Zero value",
			envKey:       "TEST_INT_ZERO",
			envValue:     "0",
			defaultValue: 10,
			expected:     0,
			expectWarn:   false,
		},
		{
			name:         "Negative value",
			envKey:       "TEST_INT_NEGATIVE",
			envValue:     "-5",
			defaultValue: 10,
			expected:     -5,
			expectWarn:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// An empty value counts as "not set" for these helpers.
			t.Setenv(tt.envKey, tt.envValue)

			// Test the function
			result := getEnvIntOrDefault(tt.envKey, tt.defaultValue)
			if result != tt.expected {
				t.Errorf("getEnvIntOrDefault() = %v, want %v", result, tt.expected)
			}
		})
	}
}

func TestLoadEnvFileAtReadsMissingValuesWithoutOverridingEnvironment(t *testing.T) {
	dir := t.TempDir()
	envPath := filepath.Join(dir, ".env")
	if err := os.WriteFile(envPath, []byte("GOFI_TEST_FROM_FILE=file-value\nGOFI_TEST_PRECEDENCE=file-value\n"), 0600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	t.Setenv("GOFI_TEST_PRECEDENCE", "environment-value")
	if err := os.Unsetenv("GOFI_TEST_FROM_FILE"); err != nil {
		t.Fatalf("Unsetenv() error = %v", err)
	}
	t.Cleanup(func() { _ = os.Unsetenv("GOFI_TEST_FROM_FILE") })

	if err := loadEnvFileAt(envPath); err != nil {
		t.Fatalf("loadEnvFileAt() error = %v", err)
	}
	if got := os.Getenv("GOFI_TEST_FROM_FILE"); got != "file-value" {
		t.Fatalf("GOFI_TEST_FROM_FILE = %q, want file-value", got)
	}
	if got := os.Getenv("GOFI_TEST_PRECEDENCE"); got != "environment-value" {
		t.Fatalf("GOFI_TEST_PRECEDENCE = %q, want environment-value", got)
	}
}

func TestEnvironmentVariableIntegration(t *testing.T) {
	tests := []struct {
		name            string
		outputDir       string
		quality         string
		logLevel        string
		expectedOutput  string
		expectedQuality int
		expectedLog     string
	}{
		{
			name:            "All environment variables set",
			outputDir:       "/tmp/test-music",
			quality:         "9",
			logLevel:        "debug",
			expectedOutput:  "/tmp/test-music",
			expectedQuality: 9,
			expectedLog:     "debug",
		},
		{
			name:            "Invalid quality - should use default",
			outputDir:       "/tmp/test",
			quality:         "7",
			logLevel:        "info",
			expectedOutput:  "/tmp/test",
			expectedQuality: 3,
			expectedLog:     "info",
		},
		{
			name:            "No environment variables - use defaults",
			outputDir:       "",
			quality:         "",
			logLevel:        "",
			expectedOutput:  "./downloads",
			expectedQuality: 3,
			expectedLog:     "info",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// An empty value counts as "not set"; t.Setenv restores the caller's values.
			t.Setenv("GOFI_OUTPUT_DIR", tt.outputDir)
			t.Setenv("GOFI_QUALITY", tt.quality)
			t.Setenv("GOFI_LOG_LEVEL", tt.logLevel)

			// Test getEnvOrDefault for output dir
			output := getEnvOrDefault("GOFI_OUTPUT_DIR", "./downloads")
			if output != tt.expectedOutput {
				t.Errorf("Expected output dir %s, got %s", tt.expectedOutput, output)
			}

			// Test getEnvIntOrDefault for quality
			quality := getEnvIntOrDefault("GOFI_QUALITY", 3)
			// Apply validation as in init()
			if quality != 1 && quality != 3 && quality != 9 {
				quality = 3
			}
			if quality != tt.expectedQuality {
				t.Errorf("Expected quality %d, got %d", tt.expectedQuality, quality)
			}

			// Test getEnvOrDefault for log level
			logLevel := getEnvOrDefault("GOFI_LOG_LEVEL", "info")
			if logLevel != tt.expectedLog {
				t.Errorf("Expected log level %s, got %s", tt.expectedLog, logLevel)
			}
		})
	}
}
