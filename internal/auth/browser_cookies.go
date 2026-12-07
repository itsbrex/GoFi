package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha1"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"
	"golang.org/x/crypto/pbkdf2"
)

// BrowserType represents different browser types
type BrowserType string

const (
	Chrome  BrowserType = "chrome"
	Firefox BrowserType = "firefox"
	Safari  BrowserType = "safari"
	Edge    BrowserType = "edge"
	Arc     BrowserType = "arc"
	Comet   BrowserType = "comet"
)

// CookieReader provides methods to read cookies from browsers
type CookieReader struct {
	browser BrowserType
	os      string

	// The keychain is asked once per reader, not once per cookie.
	passwordOnce sync.Once
	password     string
	passwordErr  error
}

// ErrInteractiveRequired means the macOS keychain did not answer in time,
// usually because it is showing a dialog and waiting for a person at the Mac.
var ErrInteractiveRequired = errors.New("the macOS keychain is waiting for approval at the Mac")

var (
	// securityTool is the macOS keychain command-line tool.
	securityTool = "security"
	// keychainTimeout is how long one keychain lookup may take.
	keychainTimeout = 10 * time.Second
)

// NewCookieReader creates a new cookie reader for the specified browser
func NewCookieReader(browser BrowserType) *CookieReader {
	return &CookieReader{
		browser: browser,
		os:      runtime.GOOS,
	}
}

// GetDeezerARL attempts to read the 'arl' cookie from deezer.com
func (cr *CookieReader) GetDeezerARL() (string, error) {
	arlValues, err := cr.GetDeezerARLs()
	if err != nil {
		return "", err
	}
	return arlValues[0], nil
}

// GetDeezerARLs returns every distinct ARL found across a browser's profiles.
func (cr *CookieReader) GetDeezerARLs() ([]string, error) {
	cookiePaths, err := cr.getCookiePaths()
	if err != nil {
		return nil, fmt.Errorf("failed to get cookie paths: %w", err)
	}

	values := make([]string, 0, len(cookiePaths))
	seen := make(map[string]struct{})
	switch cr.browser {
	case Chrome, Edge, Arc, Comet:
		for _, cookiePath := range cookiePaths {
			for _, domain := range []string{".deezer.com", "deezer.com", "www.deezer.com"} {
				arl, cookieErr := cr.getChromiumCookie(cookiePath, "arl", domain)
				if errors.Is(cookieErr, ErrInteractiveRequired) {
					return nil, cookieErr
				}
				if cookieErr != nil || arl == "" {
					continue
				}
				if _, duplicate := seen[arl]; !duplicate {
					seen[arl] = struct{}{}
					values = append(values, arl)
				}
			}
		}
	case Firefox:
		for _, cookiePath := range cookiePaths {
			arl, cookieErr := cr.getFirefoxCookie(cookiePath, "arl", ".deezer.com")
			if cookieErr == nil && arl != "" {
				values = append(values, arl)
			}
		}
	case Safari:
		arl, cookieErr := cr.getSafariCookie(cookiePaths[0], "arl", ".deezer.com")
		if cookieErr == nil && arl != "" {
			values = append(values, arl)
		}
	default:
		return nil, fmt.Errorf("unsupported browser: %s", cr.browser)
	}
	if len(values) == 0 {
		return nil, fmt.Errorf("ARL cookie not found in %s", cr.browser)
	}
	return values, nil
}

// getCookiePath returns the path to the browser's cookie database
func (cr *CookieReader) getCookiePath() (string, error) {
	paths, err := cr.getCookiePaths()
	if err != nil {
		return "", err
	}
	return paths[0], nil
}

func (cr *CookieReader) getCookiePaths() ([]string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}

	if cr.browser == Chrome || cr.browser == Edge || cr.browser == Arc || cr.browser == Comet {
		root, rootErr := cr.chromiumUserDataRoot(home)
		if rootErr != nil {
			return nil, rootErr
		}
		return chromiumCookiePaths(root)
	}

	var path string
	switch cr.os {
	case "darwin": // macOS
		switch cr.browser {
		case Firefox:
			return firefoxCookiePaths(filepath.Join(home, "Library", "Application Support", "Firefox", "Profiles"))
		case Safari:
			path = filepath.Join(home, "Library", "Cookies", "Cookies.binarycookies")
		default:
			return nil, fmt.Errorf("browser %s not supported on macOS", cr.browser)
		}
	case "linux":
		switch cr.browser {
		case Firefox:
			return firefoxCookiePaths(filepath.Join(home, ".mozilla", "firefox"))
		default:
			return nil, fmt.Errorf("browser %s not supported on Linux", cr.browser)
		}
	case "windows":
		appData := os.Getenv("APPDATA")
		switch cr.browser {
		case Firefox:
			return firefoxCookiePaths(filepath.Join(appData, "Mozilla", "Firefox", "Profiles"))
		default:
			return nil, fmt.Errorf("browser %s not supported on Windows", cr.browser)
		}
	default:
		return nil, fmt.Errorf("unsupported operating system: %s", cr.os)
	}

	if path == "" {
		return nil, fmt.Errorf("could not determine cookie path for %s on %s", cr.browser, cr.os)
	}

	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil, fmt.Errorf("cookie file not found at %s", path)
	}

	return []string{path}, nil
}

func (cr *CookieReader) chromiumUserDataRoot(home string) (string, error) {
	switch cr.os {
	case "darwin":
		switch cr.browser {
		case Chrome:
			return filepath.Join(home, "Library", "Application Support", "Google", "Chrome"), nil
		case Edge:
			return filepath.Join(home, "Library", "Application Support", "Microsoft Edge"), nil
		case Arc:
			return filepath.Join(home, "Library", "Application Support", "Arc", "User Data"), nil
		case Comet:
			return filepath.Join(home, "Library", "Application Support", "Comet"), nil
		}
	case "linux":
		switch cr.browser {
		case Chrome:
			return filepath.Join(home, ".config", "google-chrome"), nil
		case Edge:
			return filepath.Join(home, ".config", "microsoft-edge"), nil
		case Arc:
			return filepath.Join(home, ".config", "arc"), nil
		case Comet:
			return filepath.Join(home, ".config", "comet"), nil
		}
	case "windows":
		localAppData := os.Getenv("LOCALAPPDATA")
		switch cr.browser {
		case Chrome:
			return filepath.Join(localAppData, "Google", "Chrome", "User Data"), nil
		case Edge:
			return filepath.Join(localAppData, "Microsoft", "Edge", "User Data"), nil
		case Arc:
			return filepath.Join(localAppData, "Arc", "User Data"), nil
		case Comet:
			return filepath.Join(localAppData, "Comet", "User Data"), nil
		}
	}
	return "", fmt.Errorf("browser %s not supported on %s", cr.browser, cr.os)
}

func chromiumCookiePaths(root string) ([]string, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("cookie file not found under %s: %w", root, err)
	}
	profileNames := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() && (entry.Name() == "Default" || strings.HasPrefix(entry.Name(), "Profile ")) {
			profileNames = append(profileNames, entry.Name())
		}
	}
	sort.Slice(profileNames, func(left, right int) bool {
		if profileNames[left] == "Default" {
			return true
		}
		if profileNames[right] == "Default" {
			return false
		}
		return profileNames[left] < profileNames[right]
	})

	paths := make([]string, 0, len(profileNames))
	for _, profileName := range profileNames {
		for _, relative := range []string{"Cookies", filepath.Join("Network", "Cookies")} {
			candidate := filepath.Join(root, profileName, relative)
			if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
				paths = append(paths, candidate)
				break
			}
		}
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no Chromium cookie databases found under %s", root)
	}
	return paths, nil
}

func firefoxCookiePaths(profilesDir string) ([]string, error) {
	entries, err := os.ReadDir(profilesDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("no Firefox profile found")
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read Firefox profiles directory: %w", err)
	}

	paths := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		candidate := filepath.Join(profilesDir, entry.Name(), "cookies.sqlite")
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			paths = append(paths, candidate)
		}
	}
	sort.Strings(paths)
	if len(paths) == 0 {
		return nil, errors.New("no Firefox profile found")
	}
	return paths, nil
}

// getChromiumCookie reads a cookie from Chrome/Edge cookie database
func (cr *CookieReader) getChromiumCookie(dbPath, name, domain string) (string, error) {
	// Make a private unique copy of the database to avoid lock issues.
	tempDB, err := copyCookieDB(dbPath)
	if err != nil {
		return "", fmt.Errorf("failed to copy cookie database: %w", err)
	}
	defer func() { _ = os.Remove(tempDB) }()

	db, err := sql.Open("sqlite3", tempDB)
	if err != nil {
		return "", fmt.Errorf("failed to open cookie database: %w", err)
	}
	defer func() { _ = db.Close() }()

	var encryptedValue []byte
	var value string

	// Try to get both encrypted_value and value columns
	query := `SELECT encrypted_value, value FROM cookies WHERE host_key = ? AND name = ?`
	err = db.QueryRow(query, domain, name).Scan(&encryptedValue, &value)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", fmt.Errorf("cookie '%s' not found for domain '%s'", name, domain)
		}
		return "", fmt.Errorf("failed to query cookie: %w", err)
	}

	// If we have a plain text value, URL decode it and return it
	if value != "" {
		// URL decode in case it's percent-encoded
		if decoded, err := url.QueryUnescape(value); err == nil {
			value = decoded
		}
		return value, nil
	}

	// Otherwise, decrypt the encrypted value
	if len(encryptedValue) == 0 {
		return "", fmt.Errorf("cookie has no value")
	}

	// Debug: check if it's already decrypted (doesn't start with v10/v11)
	if len(encryptedValue) > 3 {
		prefix := string(encryptedValue[:3])
		if prefix != "v10" && prefix != "v11" {
			// Try to return as string if it looks like text
			possibleValue := string(encryptedValue)
			// Check if it's printable
			isPrintable := true
			for _, r := range possibleValue {
				if r < 32 || r > 126 {
					isPrintable = false
					break
				}
			}
			if isPrintable && len(possibleValue) > 50 {
				// URL decode in case it's percent-encoded
				if decoded, err := url.QueryUnescape(possibleValue); err == nil {
					possibleValue = decoded
				}
				return possibleValue, nil
			}
		}
	}

	decrypted, err := cr.decryptChromiumCookie(encryptedValue)
	if err != nil {
		return "", fmt.Errorf("failed to decrypt cookie: %w", err)
	}

	// URL decode the result in case it's percent-encoded
	if decoded, err := url.QueryUnescape(decrypted); err == nil {
		decrypted = decoded
	}

	return decrypted, nil
}

// decryptChromiumCookie decrypts Chrome/Edge encrypted cookies
func (cr *CookieReader) decryptChromiumCookie(encrypted []byte) (string, error) {
	if len(encrypted) == 0 {
		return "", nil
	}

	switch cr.os {
	case "darwin":
		return cr.decryptChromiumCookieMac(encrypted)
	case "windows":
		return cr.decryptChromiumCookieWindows(encrypted)
	case "linux":
		return cr.decryptChromiumCookieLinux(encrypted)
	default:
		return "", fmt.Errorf("unsupported OS for decryption: %s", cr.os)
	}
}

// decryptChromiumCookieMac decrypts Chrome cookies on macOS
func (cr *CookieReader) decryptChromiumCookieMac(encrypted []byte) (string, error) {
	// Check for v10 prefix
	if len(encrypted) < 3 || string(encrypted[:3]) != "v10" {
		// Not encrypted or old format
		return string(encrypted), nil
	}

	// Remove v10 prefix
	encrypted = encrypted[3:]

	// Get Chrome Safe Storage password from Keychain
	password, err := cr.getChromePassword()
	if err != nil {
		return "", fmt.Errorf("failed to get Chrome password: %w", err)
	}

	// Derive key using PBKDF2
	key := pbkdf2.Key([]byte(password), []byte("saltysalt"), 1003, 16, sha1.New)

	// Decrypt using AES-128-CBC
	return cr.decryptAES128CBC(key, encrypted)
}

// getChromePassword retrieves Chrome's Safe Storage password from macOS Keychain.
// The answer, including a timeout, is kept for the life of the reader.
func (cr *CookieReader) getChromePassword() (string, error) {
	cr.passwordOnce.Do(func() { cr.password, cr.passwordErr = cr.lookUpChromePassword() })
	return cr.password, cr.passwordErr
}

func (cr *CookieReader) lookUpChromePassword() (string, error) {
	// Different browsers use different keychain entries
	var service, account string

	switch cr.browser {
	case Chrome:
		service = "Chrome Safe Storage"
		account = "Chrome"
	case Arc:
		service = "Arc Safe Storage"
		account = "Arc"
	case Edge:
		service = "Microsoft Edge Safe Storage"
		account = "Microsoft Edge"
	case Comet:
		service = "Comet Safe Storage"
		account = "Comet"
	default:
		service = "Chrome Safe Storage"
		account = "Chrome"
	}

	// Ask the keychain, but never wait on it for long: on an unattended Mac
	// it may show a dialog that nobody is there to answer.
	ctx, cancel := context.WithTimeout(context.Background(), keychainTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, securityTool, "find-generic-password", "-w", "-s", service, "-a", account)
	cmd.WaitDelay = 500 * time.Millisecond
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ErrInteractiveRequired
	}
	if err != nil {
		// Fallback to default password if keychain access fails
		return "Chrome Safe Storage", nil
	}
	return strings.TrimSpace(string(output)), nil
}

// decryptChromiumCookieWindows decrypts Chrome cookies on Windows
func (cr *CookieReader) decryptChromiumCookieWindows(encrypted []byte) (string, error) {
	// On Windows, Chrome uses DPAPI
	// This is a placeholder - actual implementation would use Windows DPAPI
	return "", errors.New("cookie decryption on Windows is not implemented")
}

// decryptChromiumCookieLinux decrypts Chrome cookies on Linux
func (cr *CookieReader) decryptChromiumCookieLinux(encrypted []byte) (string, error) {
	// Check for v10 or v11 prefix
	if len(encrypted) < 3 {
		return string(encrypted), nil
	}

	version := string(encrypted[:3])
	if version != "v10" && version != "v11" {
		// Not encrypted
		return string(encrypted), nil
	}

	// Remove version prefix
	encrypted = encrypted[3:]

	// Default Chrome password on Linux
	password := "peanuts"

	// Derive key using PBKDF2
	key := pbkdf2.Key([]byte(password), []byte("saltysalt"), 1, 16, sha1.New)

	// Decrypt using AES-128-CBC
	return cr.decryptAES128CBC(key, encrypted)
}

// decryptAES128CBC decrypts data using AES-128-CBC
func (cr *CookieReader) decryptAES128CBC(key, encrypted []byte) (string, error) {
	if len(encrypted) < aes.BlockSize {
		return "", errors.New("encrypted data too short")
	}

	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}

	// Extract IV (first 16 bytes)
	iv := encrypted[:aes.BlockSize]
	encrypted = encrypted[aes.BlockSize:]

	// Decrypt
	mode := cipher.NewCBCDecrypter(block, iv)
	decrypted := make([]byte, len(encrypted))
	mode.CryptBlocks(decrypted, encrypted)

	// Remove PKCS7 padding
	padding := int(decrypted[len(decrypted)-1])
	if padding > 0 && padding <= aes.BlockSize {
		decrypted = decrypted[:len(decrypted)-padding]
	}

	// Clean the result - remove any non-printable characters at the beginning
	result := string(decrypted)

	// Find the start of what looks like a valid ARL token
	// ARL tokens typically start with alphanumeric characters and are long
	startIdx := -1
	for i := 0; i < len(result)-50; i++ { // Need at least 50 chars for a valid ARL
		// Look for a sequence that starts with alphanumeric and continues for a reasonable length
		if (result[i] >= 'a' && result[i] <= 'z') || (result[i] >= 'A' && result[i] <= 'Z') || (result[i] >= '0' && result[i] <= '9') {
			// Check if the next several characters are also valid ARL characters
			validSequence := true
			validCount := 0
			for j := i; j < len(result) && j < i+20; j++ {
				char := result[j]
				if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') ||
					char == '_' || char == '-' || char == '.' || char == '~' || char == '+' || char == '/' || char == '=' {
					validCount++
				} else {
					validSequence = false
					break
				}
			}
			// If we found a good sequence of valid characters, use this as the start
			if validSequence && validCount >= 10 {
				startIdx = i
				break
			}
		}
	}

	if startIdx >= 0 {
		result = result[startIdx:]
	}

	// Additional check: if result starts with a single non-hex character followed by a long hex string,
	// it might be a decryption artifact - remove the first character
	if len(result) > 100 && len(result) > 1 {
		firstChar := result[0]
		// If first character is not a hex digit but the rest looks like an ARL token
		if !isLowerHex(rune(firstChar)) {
			// Check if everything after the first character looks like a valid ARL token
			possibleARL := result[1:]
			isValidARL := true
			hexCount := 0
			for _, char := range possibleARL {
				if isLowerHex(char) {
					hexCount++
				} else if !isASCIILetter(char) && !strings.ContainsRune("_-.~+/=", char) {
					isValidARL = false
					break
				}
			}
			// If the rest looks like a valid ARL with mostly hex characters, remove the first character
			if isValidARL && float64(hexCount) > float64(len(possibleARL))*0.8 {
				result = possibleARL
			}
		}
	}

	return strings.TrimSpace(result), nil
}

// getFirefoxCookie reads a cookie from Firefox cookie database
func (cr *CookieReader) getFirefoxCookie(dbPath, name, domain string) (string, error) {
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		return "", fmt.Errorf("failed to open Firefox cookie database: %w", err)
	}
	defer func() { _ = db.Close() }()

	var value string
	query := `SELECT value FROM moz_cookies WHERE host = ? AND name = ?`
	err = db.QueryRow(query, domain, name).Scan(&value)
	if err != nil {
		if err == sql.ErrNoRows {
			return "", fmt.Errorf("cookie '%s' not found for domain '%s'", name, domain)
		}
		return "", fmt.Errorf("failed to query Firefox cookie: %w", err)
	}

	// URL decode in case it's percent-encoded
	if decoded, err := url.QueryUnescape(value); err == nil {
		value = decoded
	}

	return value, nil
}

// getSafariCookie reads a cookie from Safari (macOS only)
func (cr *CookieReader) getSafariCookie(dbPath, name, domain string) (string, error) {
	// Safari uses a binary plist format for cookies
	// This is a placeholder - actual implementation would parse .binarycookies format
	return "", errors.New("cookie reading from Safari is not implemented")
}

func copyCookieDB(source string) (path string, err error) {
	input, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer func() { _ = input.Close() }()

	temp, err := os.CreateTemp("", "gofi-browser-cookies-*.sqlite")
	if err != nil {
		return "", err
	}
	path = temp.Name()
	defer func() {
		if closeErr := temp.Close(); err == nil && closeErr != nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	if err = temp.Chmod(0o600); err != nil {
		return path, err
	}
	_, err = io.Copy(temp, input)
	return path, err
}

// GetARLFromAnyBrowser tries to get the ARL cookie from any available browser
func GetARLFromAnyBrowser() (string, error) {
	browsers := []BrowserType{Chrome, Firefox, Edge, Arc, Comet}
	// Don't add Safari on macOS since it's not implemented yet
	// if runtime.GOOS == "darwin" {
	// 	browsers = append(browsers, Safari)
	// }

	var lastErr error
	var checkedBrowsers []string

	for _, browser := range browsers {
		reader := NewCookieReader(browser)
		arl, err := reader.GetDeezerARL()
		if err == nil && arl != "" {
			return arl, nil
		}

		// Skip "not implemented" errors
		if err != nil && !strings.Contains(err.Error(), "not implemented") {
			// For Arc, store more specific error info
			if browser == Arc {
				lastErr = fmt.Errorf("%s: %w", browser, err)
			} else {
				lastErr = err
			}
			checkedBrowsers = append(checkedBrowsers, string(browser))
		}
	}

	if len(checkedBrowsers) == 0 {
		return "", errors.New("no supported browsers found")
	}

	if lastErr != nil {
		return "", fmt.Errorf("failed to get ARL cookie from browsers (%s)", strings.Join(checkedBrowsers, ", "))
	}
	return "", errors.New("no ARL cookie found in any browser")
}

// GetValidARLFromAnyBrowser returns the first browser ARL accepted by Deezer.
func GetValidARLFromAnyBrowser(ctx context.Context) (string, BrowserType, error) {
	browsers := []BrowserType{Chrome, Firefox, Edge, Arc, Comet}
	return findValidBrowserARL(
		browsers,
		func(browser BrowserType) ([]string, error) {
			return NewCookieReader(browser).GetDeezerARLs()
		},
		func(arl string) error {
			return ValidateARLSession(ctx, arl)
		},
	)
}

func findValidBrowserARL(
	browsers []BrowserType,
	read func(BrowserType) ([]string, error),
	validate func(string) error,
) (string, BrowserType, error) {
	var lastErr error
	checked := make([]string, 0, len(browsers))
	seen := make(map[string]struct{}, len(browsers))

	for _, browser := range browsers {
		arlValues, err := read(browser)
		if errors.Is(err, ErrInteractiveRequired) {
			// Do not go on to other browsers: each could raise another dialog.
			return "", "", fmt.Errorf("%s: %w", browser, err)
		}
		if err != nil || len(arlValues) == 0 {
			continue
		}
		for _, arl := range arlValues {
			arl = cleanARLToken(arl)
			if _, duplicate := seen[arl]; duplicate {
				continue
			}
			seen[arl] = struct{}{}
			checked = append(checked, string(browser))
			if err := validate(arl); err != nil {
				lastErr = fmt.Errorf("%s: %w", browser, err)
				continue
			}
			return arl, browser, nil
		}
	}

	if lastErr != nil {
		return "", "", fmt.Errorf("no authenticated Deezer ARL found in browsers (%s): %w", strings.Join(checked, ", "), lastErr)
	}
	return "", "", errors.New("no Deezer ARL cookie found in supported browsers")
}

// ParseCookieString parses a cookie string and extracts the ARL value
func ParseCookieString(cookieString string) (string, error) {
	originalString := strings.TrimSpace(cookieString)

	// Try to handle base64 encoded cookies
	if decoded, err := base64.StdEncoding.DecodeString(originalString); err == nil && len(decoded) > 0 {
		// Only use decoded if it contains valid text
		decodedStr := string(decoded)
		if strings.Contains(decodedStr, "arl") || strings.Contains(decodedStr, "ARL") {
			cookieString = decodedStr
		} else {
			cookieString = originalString
		}
	} else {
		cookieString = originalString
	}

	// Parse cookie string format: "name=value; name2=value2; ..."
	if strings.Contains(cookieString, "=") {
		cookies := strings.SplitSeq(cookieString, ";")
		for cookie := range cookies {
			parts := strings.SplitN(strings.TrimSpace(cookie), "=", 2)
			if len(parts) == 2 && strings.ToLower(parts[0]) == "arl" {
				value := strings.TrimSpace(parts[1])
				// URL decode in case it's percent-encoded
				if decoded, err := url.QueryUnescape(value); err == nil {
					value = decoded
				}
				return value, nil
			}
		}
	}

	// Check if the string itself is just the ARL value (long alphanumeric string)
	if len(cookieString) >= 50 && !strings.Contains(cookieString, "=") && !strings.Contains(cookieString, ";") && !strings.Contains(cookieString, " ") {
		// Validate it looks like an ARL token
		validChars := true
		for _, r := range cookieString {
			if !isASCIILetter(r) && !isASCIIDigit(r) && r != '_' && r != '-' {
				validChars = false
				break
			}
		}
		if validChars {
			return cookieString, nil
		}
	}

	return "", errors.New("ARL cookie not found in cookie string")
}

// isLowerHex reports whether c is a lower-case hexadecimal digit.
func isLowerHex(c rune) bool {
	return isASCIIDigit(c) || (c >= 'a' && c <= 'f')
}

// isASCIIDigit reports whether c is an ASCII decimal digit.
func isASCIIDigit(c rune) bool {
	return c >= '0' && c <= '9'
}

// isASCIILetter reports whether c is an ASCII letter.
func isASCIILetter(c rune) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
