package gate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/sys/unix"
)

// GitHub App의 인증서명은 설치 토큰 발급에만 사용한다.
func ghAssertion(clientID string) (string, error) {
	raw, err := os.ReadFile(os.Getenv("PUSHMAN_GITHUB_PRIVATE_KEY_FILE"))
	if err != nil || clientID == "" {
		return "", ghUnavailable
	}
	key, err := jwt.ParseRSAPrivateKeyFromPEM(raw)
	if err != nil || key.N.BitLen() < 2048 {
		return "", ghUnavailable
	}
	now := time.Now()
	claims := jwt.RegisteredClaims{
		Issuer: clientID, IssuedAt: jwt.NewNumericDate(now.Add(-time.Minute)),
		ExpiresAt: jwt.NewNumericDate(now.Add(8 * time.Minute)),
	}
	signed, err := jwt.NewWithClaims(jwt.SigningMethodRS256, claims).SignedString(key)
	if err != nil {
		return "", ghUnavailable
	}
	return signed, nil
}

// GitHub가 확인한 저장소 ID와 이름이 모두 등록 당시와 같아야 한다.
// 새 이름이나 소유권 이전은 관리자가 다시 확인한 뒤 연결한다.
func ghInstallationToken(ctx context.Context, remote string, installationID, repositoryID int64, write bool) (string, error) {
	name := publicRemote(remote)
	if name == "" || remote != "https://github.com/"+name+".git" || installationID <= 0 || repositoryID <= 0 {
		return "", ghUnavailable
	}
	assertion, err := ghAssertion(os.Getenv("PUSHMAN_GITHUB_CLIENT_ID"))
	if err != nil {
		return "", err
	}
	right := "read"
	if write {
		right = "write"
	}
	payload, _ := json.Marshal(map[string]any{"repository_ids": []int64{repositoryID}, "permissions": map[string]string{"contents": right}})
	var issued struct {
		Token       string    `json:"token"`
		Expiry      time.Time `json:"expires_at"`
		Permissions struct {
			Contents string `json:"contents"`
		} `json:"permissions"`
	}
	path := fmt.Sprintf("/app/installations/%d/access_tokens", installationID)
	if err := ghAPI(ctx, assertion, path, payload, &issued); err != nil {
		return "", err
	}
	if issued.Token == "" || strings.ContainsAny(issued.Token, "\r\n\x00") || issued.Permissions.Contents != right || !issued.Expiry.After(time.Now().Add(5*time.Minute)) {
		return "", ghUnavailable
	}
	var access struct {
		Total int            `json:"total_count"`
		Items []ghRepository `json:"repositories"`
	}
	if err := ghAPI(ctx, issued.Token, "/installation/repositories?per_page=2", nil, &access); err != nil {
		return "", err
	}
	if access.Total != 1 || len(access.Items) != 1 {
		return "", ghUnavailable
	}
	item := access.Items[0]
	if item.ID != repositoryID || item.FullName != name || item.Archived || item.Disabled {
		return "", ghUnavailable
	}
	return issued.Token, nil
}

// Git은 같은 토큰을 여러 번 요청할 수 있다. 디스크에 저장하지 않고,
// 호출한 프로세스의 익명 메모리 파일을 열어 두었다가 내보내기가 끝나면 닫는다.
func githubExportEnv(ctx context.Context, remote string, installationID, repositoryID int64, write bool) ([]string, func(), error) {
	noop := func() {}
	token, err := ghInstallationToken(ctx, remote, installationID, repositoryID, write)
	if err != nil {
		return nil, noop, err
	}
	fd, err := unix.MemfdCreate("pushman-git", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, noop, ghUnavailable
	}
	file := os.NewFile(uintptr(fd), "pushman-git")
	cleanup := func() { _ = file.Close() }
	if _, err = file.WriteString(token); err != nil {
		cleanup()
		return nil, noop, ghUnavailable
	}
	if _, err = unix.FcntlInt(file.Fd(), unix.F_ADD_SEALS, unix.F_SEAL_SEAL|unix.F_SEAL_WRITE|unix.F_SEAL_GROW|unix.F_SEAL_SHRINK); err != nil {
		cleanup()
		return nil, noop, ghUnavailable
	}
	helper := fmt.Sprintf(`!f() { test "$1" = get && printf 'username=x-access-token\npassword=%%s\n' "$(cat /proc/%d/fd/%d)"; }; f`, os.Getpid(), fd)
	return gitEnv(
		"GIT_CONFIG_COUNT=4",
		"GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=",
		"GIT_CONFIG_KEY_1=credential.useHttpPath", "GIT_CONFIG_VALUE_1=true",
		"GIT_CONFIG_KEY_2=credential."+remote+".helper", "GIT_CONFIG_VALUE_2="+helper,
		"GIT_CONFIG_KEY_3=http.followRedirects", "GIT_CONFIG_VALUE_3=false",
	), cleanup, nil
}
