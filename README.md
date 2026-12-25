# PushMan

![버전 v0.1.0](https://img.shields.io/badge/version-v0.1.0-444444) [![통문 설치판 v0.0.1](https://img.shields.io/badge/tongctl-v0.0.1-222222)](https://github.com/tongmun/tongctl/releases/tag/v0.0.1)

PushMan은 Git 원본 저장소를 갖고 책임지는 쿠버토문이다. Kubernetes에서 돌며, 작업본과 GitHub 사이에 선다.

```
작업본 → PushMan(검사, 보관) → GitHub(준비된 것만)
```

목표는 하나다. **원본 저장소에 비밀이 없고, 공개할 준비가 된 것만 GitHub에 올라가 있다.**

| 문 | 때 | 하는 일 |
|---|---|---|
| 들어오는 문 | 푸시를 받기 전(`pre-receive`) | 비밀로 보이는 값이 있으면 푸시를 거절한다. 저장소에 들어오지 않는다 |
| 나가는 문 | 푸시를 받은 뒤(`post-receive`)와 내보낼 때 | LICENSE, README, NOTICE, 판 표기가 준비됐는지 확인해 푸시한 쪽에 알린다. 준비되지 않아도 푸시는 받는다 |

판단에 LLM을 쓰지 않는다. 판정은 [Tangdown 정책](yongol/cli/services/policy/)이 한다. 책상에서 쓰는 [park-jun-woo/pushman](https://github.com/park-jun-woo/pushman)과는 다른 프로그램이다. [라이선스](LICENSE) · [제3자 고지](NOTICE)

## 통문에서 저장소 관리하기

**모든 파드의 Git 원본은 PushMan이다.** GitHub는 선택 사항이다. 연결하지 않거나 GitHub가 응답하지 않아도 내부 저장소의 목록·설정 조회, SSH 푸시와 가져오기는 계속된다.

1. 관리자가 통문에 로그인하고 FrontMan의 MAN 탭에서 PushMan을 연다.
2. 저장소를 검색하고 마지막 푸시와 반출 기록을 확인한다. 이 기록은 GitHub의 실시간 상태와 다를 수 있다.
3. **내부 전용**을 선택하면 반출을 금지한다. **명시 반출**은 관리자가 따로 `pushman export`를 실행할 때만 허용한다. 기존 원격 또는 GitHub 계정에서 허용한 저장소를 고르고 **정책 저장**을 누른다. 설정만 바꿔서는 커밋이 전송되지 않는다.

처음에는 등록 목록에 원격이 있는 저장소만 명시 반출이다. 정책을 한 번 저장하면 PostgreSQL의 `pushman.policies`가 우선한다. 다른 관리자가 먼저 고쳤다면 새 설정을 확인한 뒤 다시 결정한다. 앞선 반출의 결과가 아직 불분명하면 원격 변경을 막는다. 이때도 내부 전용 전환은 할 수 있다. 기존 원격에 대한 결과 확인은 계속한다.

### 통문 관리자 설정

- 기존 SSH 전용 설치는 그대로 쓸 수 있다. ConfigMap `pushman-access`의 선택 항목 `admin-emails`에 허용할 소문자 이메일을 쉼표로 구분해 지정하고 파드를 다시 띄우면 관리 서버도 시작한다. 비워 두면 웹 포트를 열지 않는다.
- 통문의 서비스 목록에서 이름은 `pushman`, 그룹은 `MAN`, 원본은 `http://pushman-web.pushman.svc:8080`으로 등록한다. 허용한 사용자만 통문 HTTPS를 거쳐 `/pushman/`으로 들어온다. 통문에서 허용한 사람 중 PushMan 관리자 명단에 있는 사람만 조회하고 변경할 수 있다.
- 신원을 담는 `X-Tongmun-Email`은 통문만 넣어야 한다. **NetworkPolicy를 집행하는 CNI에서 다른 파드의 접근이 실제 차단되는지 확인한 뒤** 관리자를 등록한다. 노드 자체에서 오는 접속은 이 정책만으로 막을 수 없다. 웹 포트를 외부로 노출하지 않는다. 갱신 요청은 통문이 보존한 HTTPS 출처와 호스트를 대조한다.
- 웹 API는 `GET /api/pushman/repos`와 `PUT /api/pushman/policy`다. 반출 실행은 기존 명령으로만 한다. RoleMan의 위임 판정과 프론티어의 `tongctl` 정책 변경은 아직 지원하지 않는다.

### GitHub App 연결하기

관리 화면에서 새로 연결할 때 쓴다. 기존 개인 토큰 방식의 등록 원격은 그대로 사용할 수 있다.

1. GitHub App에 필요한 저장소만 허용하고 Contents 읽기·쓰기를 지정한다. 사용자 승인 콜백은 `https://<통문 호스트>/pushman/`으로 등록한다. 설치 완료 시 별도 리디렉션은 사용하지 않는다.
2. 기존 Secret `pushman-github`에 `app-slug`, `client-id`, `callback-url`, `client-secret`, `private-key`를 넣고 파드를 다시 띄운다. 기존 개인 토큰을 쓰고 있다면 `token`을 유지한다. 비밀 값은 저장소에 넣지 않는다. 외부 중계 계층에서도 콜백의 쿼리와 본문을 기록하지 않도록 한다.
3. 화면에서 앱을 필요한 개인 계정과 조직에 설치하고 **GitHub 계정 연결**을 누른다. 사용자가 승인한 설치 중 쓰기 권한이 있는 활성 저장소만 선택할 수 있다. 조직의 모든 저장소를 자동으로 연결하지 않는다.

계정 승인에는 일회용 상태값과 PKCE를 쓴다. 사용자 자격은 승인 시작부터 10분 동안 단일 파드 메모리에서만 유지한다. 만료되거나 파드를 재시작하면 다시 연결한다. 저장한 반출 설정은 그대로 유지된다. 명시 반출 때는 사용자 자격 대신 선택한 설치와 저장소 하나에 한정한 앱 토큰을 요청하고 저장소 이름과 ID를 대조한다. 설정을 내부 전용으로 바꾸어도 GitHub에 이미 보낸 이력은 남는다.

## 푸시하는 쪽

표준 `git`과 SSH 키만 있으면 된다. 운영자가 공개 키와 저장소 이름을 등록해 두어야 한다([등록](#공개-키와-저장소-등록)).

```sh
git remote add origin ssh://git@<주소>:30022/<저장소 이름>.git
git push origin main
```

- 주소는 클러스터 밖에서는 노드 주소와 포트 30022, 클러스터 안에서는 `pushman.pushman.svc:2222`다.
- 등록된 키가 아니면 접속이 거절된다. 비밀번호 인증은 없다. 셸도 없다. `git push`와 `git fetch`(`clone` 포함)만 된다.
- 결과는 푸시한 터미널에 `remote:`로 바로 보인다.

비밀이 있을 때:

```
remote: PushMan: 받지 않았습니다. 비밀로 보이는 값이 있습니다.
remote:   ee41965e421d conf/app.yaml:2  비밀번호 자리에 직접 적힌 값 (password-value)
remote: 그 값을 이력에서 지우고 다시 푸시하세요. 예시 값이 필요하면 예시 값 규격에 있는 값을 씁니다. 승인으로 통과시키는 길은 없습니다.
 ! [remote rejected] main -> main (pre-receive hook declined)
```

받았지만 공개할 준비가 안 됐을 때:

```
remote: PushMan: main을(를) 받았습니다. 아직 GitHub에 공개할 상태가 아닙니다.
remote:   - 최상위에 LICENSE가 없습니다
remote:   - 최상위에 README가 없습니다
```

준비됐을 때:

```
remote: PushMan: main을(를) 받았습니다. GitHub에 공개할 준비가 됐습니다(판 0.3.0). 내보내기는 따로 결정합니다.
```

## 들어오는 문

- **들어오는 커밋이 더한 줄 전부와 커밋·태그의 원문(메시지, 작성자, 그 밖의 머리 줄)을 본다.** 마지막 상태만 보지 않는다. 중간 커밋에 넣었다가 다음 커밋에서 뺀 값도 걸린다. 저장소에 이미 있는 커밋은 다시 보지 않는다. 병합 커밋은 첫 부모와의 차이를 본다.
- 한 번의 푸시에 가지가 여럿이면 하나라도 걸릴 때 전부 받지 않는다.
- 거절할 때 커밋, 파일, 줄, 걸린 기준을 알린다. 값은 출력과 기록 어디에도 내보이지 않는다. 걸린 곳은 100곳까지만 적는다.
- 거절한 푸시의 객체는 저장소에 남지 않는다(Git의 격리 폴더에서 버려진다).
- **승인으로 푸는 길은 없다.** 예외 옵션, 우회 플래그, 건별 허용 목록이 없다. 거절되면 그 값을 이력에서 지우고 다시 푸시한다.
- 기록을 남길 PostgreSQL에 닿지 않거나 커밋을 끝까지 검사하지 못하면 받지 않는다.
- 긴 줄과 큰 파일도 끝까지 본다. 대체 객체(`refs/replace/`)는 따르지 않고 실제 커밋을 본다.
- 커밋이 아니라 파일이나 폴더를 바로 가리키는 가지와 태그는 검사할 수 없으므로 받지 않는다.
- **보지 못하는 것이 있다.** 파일·가지·태그 이름에 든 값, 머리말과 본문을 두 커밋에 나눠 넣은 개인 키, 압축 파일 안의 값은 걸리지 않는다.

### 비밀로 보는 것

감지기는 [`yongol/cli/custom/pkg/secretscan`](yongol/cli/custom/pkg/secretscan/)에 있다. Git, 통문, Kubernetes를 모르는 독립 패키지다. 기준은 좁다. 풀어 줄 길이 없으므로 잘못 거르면 일이 막히기 때문이다.

| 기준 | 걸리는 것 |
|---|---|
| `private-key` | 개인 키 머리말(`BEGIN … PRIVATE KEY`) 뒤에 키 본문이 이어질 때. 머리말만 적은 설명글은 걸리지 않는다 |
| `aws-access-key-id` | `AKIA`나 `ASIA`로 시작하는 20자 |
| `github-token` | `ghp_`·`gho_`·`ghu_`·`ghs_`·`ghr_`와 `github_pat_` 토큰 |
| `gitlab-token`, `slack-token`, `anthropic-key`, `openai-key`, `google-api-key`, `stripe-key`, `npm-token` | 각 서비스의 정해진 접두어와 길이 |
| `password-value` | 이름이 `password`·`passwd`·`pwd`·`secret`·`token`·`api_key`로 끝나는 자리에 직접 적힌 값 |
| `url-password` | `scheme://사용자:값@호스트` 꼴 주소의 값 |

`password-value`와 `url-password`는 값이 **8자 이상이고, 공백이 없고, 글자와 숫자가 함께 있을 때만** 걸린다. 다음은 걸리지 않는다.

- 빈 값, 글자만 있는 값, 8자보다 짧은 값
- 다른 값을 가리키거나 채울 자리를 나타내는 꼴: `$`로 시작, `${…}`, `$(…)`, `{{…}}`, `%s`·`%v`·`%d`·`%q`, `<…>`
- 코드에서 따옴표 없이 적힌 것(변수나 함수 호출이다). 따옴표 없는 값은 `.env`·`.properties`·`.ini`·`.cfg`·`.conf`·`.yaml`·`.yml` 파일과, 대문자 환경변수 꼴(`NAME=값`)에서만 읽는다. 이때 `/`, `./`, `../`, `~/`로 시작하는 경로는 뺀다.

### 예시 값 규격

**예시 값 규격에 적힌 값만 비밀로 보지 않는다.** 규격은 [`examples.txt`](yongol/cli/custom/pkg/secretscan/examples.txt)다. 한 줄에 값 하나다. 사람이 고치고, 고치면 이미지를 다시 만든다. 지금 적힌 값은 `test1234!` 하나다. 문서와 시험에 예시 비밀번호가 필요하면 이 값을 쓴다.

감지가 틀렸으면 그 한 건을 통과시키지 않고 감지 기준이나 규격을 고친다.

## 나가는 문

**가지의 끝 커밋**을 본다. 저장소 분류는 두지 않는다. 모든 저장소를 공개할 저장소의 요건으로 본다.

| 확인 | 준비된 것 |
|---|---|
| 라이선스 | 최상위에 내용이 있는 `LICENSE`(또는 `COPYING`, `UNLICENSE`)가 있다 |
| README | 최상위에 내용이 있는 `README`가 있다 |
| NOTICE | 직접 의존성이 있으면 최상위에 `NOTICE`가 있고, 의존성마다 이름이 거기 나온다 |
| 판 표기 | 판을 적은 곳이 하나 이상 있고 모두 같다 |

- 직접 의존성은 추적하는 `go.mod`(`// indirect`와 저장소 안 폴더로 바꿔 둔 것 제외)와 `package.json`의 `dependencies`에서 읽는다. 깊이 4단계까지 보고 `node_modules`, `vendor`, `testdata` 아래는 보지 않는다.
- NOTICE에서는 Go 모듈을 모듈 경로, 주 버전 꼬리(`/v5`)를 뗀 경로, 또는 `소유자/저장소`로 찾는다. npm 패키지는 이름으로 찾는다. **NOTICE에 적힌 버전과 라이선스 종류는 견주지 않는다.**
- 판을 읽는 곳: `yongol/manifest.yaml`, `yongol/<앱>/api/opencli.yaml`·`openapi.yaml`, `package.json`, `pyproject.toml`, `Cargo.toml`, README에서 저장소 이름 뒤에 붙은 판(`이름:1.2.3`, `이름@v1.2.3`, `이름 1.2.3`), 가지 끝 커밋에 붙은 `v1.2.3` 꼴 태그.
- 읽지 못하거나 해석하지 못한 파일이 있으면 준비된 것으로 보지 않는다.
- 태그가 들어오면 그 커밋이 끝인 가지를 다시 확인한다.

## 내보내기

**준비됐다고 자동으로 GitHub에 올리지 않는다.** 사람이 명령을 실행할 때만 내보낸다. 그 실행이 한 번의 결정이다.

```sh
kubectl -n pushman exec pushman-0 -- pushman export <저장소 이름> <가지>
```

- 명시 반출 방침과 반출할 원격이 필요하다. 저장소 목록의 원격이나 웹에서 연결한 GitHub App 저장소를 쓴다.
- 가지의 끝이 나가는 문을 통과하지 못하면 내보내지 않고 까닭을 적는다.
- 보내기 전에 원격의 가지를 읽는다. 이미 그 커밋이거나 그 커밋을 조상으로 가지면 보내지 않고 성공으로 적는다. 원격에만 있는 커밋이 있으면 거절한다. 강제로 덮어쓰지 않는다. 태그는 내보내지 않는다.
- 한 저장소의 내보내기는 한 번에 하나만 돈다. 앞선 것이 끝나지 않았으면 30초까지 기다리고, 그래도 끝나지 않으면 하지 않는다.
- 도중에 죽거나 연결이 끊겨 원격에 나갔는지 모르면 끝을 적지 않는다. `pushman serve`가 뜰 때와 30초마다 원격을 확인해 `exported`, `export-refused`, `export-failed` 중 하나로 적는다. 원격이 늦게 마칠 수 있으므로 원격에 없다는 것(`export-failed`)은 시작한 지 6분 남짓 지나야 적는다. 원격에 닿지 않으면 모르는 채로 두고 다시 본다. 확인만 하고 다시 내보내지는 않는다.
- 결과를 모르는 내보내기가 있어도 같은 가지를 바로 다시 내보낼 수 있다. 원격에 닿으면 앞 건을 먼저 확인하고, 아직 원격에 없으면 앞 건을 열어 둔 채 새로 내보낸다. 원격에 닿지 않으면 내보내지 않는다. 앞선 푸시가 늦게 닿아도 강제가 아니므로 새로 내보낸 가지를 되돌리지 못한다. 같은 커밋을 다시 내보냈으면 끝 기록 하나가 앞 건까지 닫는다.
- 결과를 모르는 사이에 저장소 목록에서 원격을 바꾸거나 뺀 것은 확인하지 않는다.
- 기존 목록의 원격이 `https://github.com/`으로 시작하면 **GitHub 개인 토큰**으로 인증한다. 토큰은 `PUSHMAN_GITHUB_TOKEN_FILE`이 가리키는 파일에서 Git이 물을 때만 읽는다. 환경변수, 명령 인자, 원격 주소, 저장소 설정, 출력, 기록에 값이 남지 않는다. 다른 주소로 내보낼 때는 토큰을 보내지 않는다.
- 앱으로 연결한 원격에는 결과 확인용 읽기 토큰과 반출용 쓰기 토큰을 구분한다. 앱 자격이 없을 때 개인 토큰을 대신 쓰지 않는다. 받는 문과 준비 확인은 토큰 없이도 돈다.

## 기록

PostgreSQL의 `pushman.events` 표에 남긴다. 표는 `pushman serve`가 처음 뜰 때 만든다.

| `kind` | 뜻 |
|---|---|
| `rejected` | 들어오는 문에서 거절했다. `detail`에 사유와 걸린 곳(커밋, 파일, 줄, 기준) |
| `received` | 가지나 태그의 변경을 받았다(지운 것 포함) |
| `policy-changed` | 정책 변경과 함께 같은 트랜잭션에 기록한다. `pusher`는 관리자 이메일이고 `detail`은 변경 전후 정책이다. MsgMan에 발행하지 않는다 |
| `ready`, `not-ready` | 받은 가지의 끝이 공개할 준비가 됐는지. `detail`에 문제 목록과 판 표기 |
| `export-started`, `exported`, `export-failed`, `export-refused` | 내보내기를 시작했다, 원격에 있다, 실패했다, 준비되지 않았거나 원격의 이력이 달라 하지 않았다. `export-started` 뒤에 같은 `new_rev`의 끝이 없으면 도는 중이거나 결과를 아직 모르는 것이다. 준비되지 않았거나 GitHub 자격이 없어 시작하지 않은 것의 기록은 그 끝이 아니다 |

열은 `id`, `at`, `kind`, `repo`, `ref`, `old_rev`, `new_rev`, `pusher`(공개 키 줄의 설명 또는 정책을 편집한 관리자 이메일), `detail`, `sent_at`(MsgMan의 접수 응답을 받은 뒤 DB에 기록한 시각)이다. 비밀 값은 기록하지 않는다.

```sh
kubectl -n postgres exec postgres-0 -- psql -U postgres -d pushman -c 'SELECT at, kind, repo, ref, pusher FROM pushman.events ORDER BY id DESC LIMIT 20'
```

## MsgMan 연결

MsgMan 연결을 설정하면 `received`, `rejected`, `ready`, `not-ready` 기록을 순서대로 MsgMan에 발행한다. 클러스터 안의 MsgMan Service에 WSS 상호 TLS로 직접 붙고 통문을 거치지 않는다. 설정하지 않으면 발행하지 않고 두 문은 그대로 돈다. MsgMan이 접수하지 못한 기록은 표에 남아 있다가 다시 접속했을 때 같은 ID로 보낸다.

| 주제 | 때 |
|---|---|
| `git.push.received` | 푸시를 받았다 |
| `git.push.rejected` | 푸시를 거절했다 |
| `git.publish.ready` | 받은 가지가 공개할 준비가 됐다 |
| `git.publish.not-ready` | 받은 가지가 아직 준비되지 않았다 |

메시지의 `id`는 `pushman-<기록 id>`, `subject`는 저장소 이름이다. `payload`에는 `repo`, `ref`, `old`, `new`, `pusher`, `detail`이 있다. 수신자를 정하지 않은 보고다. PushMan은 구독하지 않는다.

메시지는 일어난 일을 알릴 뿐이다. Git의 푸시와 가져오기는 SSH로, GitHub로 내보내기는 PushMan이 직접 한다. 둘 다 MsgMan이나 통문을 지나지 않는다. 통문은 관리 화면과 API를 중계한다. MsgMan 명령 구독은 없다.

관리자는 인스턴스 `pushman`에 위 네 주제의 발행을 승인한다. 구독 목록은 비운다. 요청한 네 주제 중 하나라도 승인되지 않으면 등록 전체가 거절된다. [수동 승인](https://github.com/tongmun/tongmun#승인과-철회)과 [TRMan 관리](#자동-재연결과-승인-확인)는 구분한다. MsgMan이 신뢰하는 CA로 클라이언트 인증서를 발급해 Secret `pushman-tongmun`에 넣는다. Secret과 환경변수의 이름은 통문에 붙던 때의 것을 그대로 쓴다.

| 키 | 내용 |
|---|---|
| `url` | MsgMan의 주소. 예: `wss://msgman.msgman.svc:8443/ws`. 환경에 맞게 바꾼다 |
| `ca.crt` | MsgMan 서버 인증서를 발급한 CA. 서버 인증서의 DNS 이름은 `url`의 이름과 같아야 한다 |
| `tls.crt`, `tls.key` | 승인된 URI SAN이 든 클라이언트 인증서와 개인 키 |

평문 `ws` 주소와 통문 서비스의 주소(`tongmun.tongmun.svc` 등)로는 접속하지 않는다. 까닭을 로그에 적고 기록은 보내지 않은 채 둔다. 통문의 IP나 별칭은 이 검사로 가려내지 못한다. 해당 주소와 인증서 이름이 일치하고 CA도 신뢰하면 연결될 수 있으므로 `url`에 MsgMan Service 주소를 지정하고 `ca.crt`에는 MsgMan 서버의 CA만 넣는다.

`url`은 파드가 뜰 때 읽는다. Secret을 고친 뒤에는 `kubectl -n pushman rollout restart statefulset/pushman`을 실행한다.

### 자동 재연결과 승인 확인

[발행 루프](yongol/cli/custom/pkg/gate/serve.go)는 시작할 때 DB에 연결하고 MsgMan 주소가 있으면 직접 연결해 네 주제를 등록한다. **접속·등록·발행 또는 DB 처리 오류로 루프가 끝나면 30초 뒤 다시 연결하고 등록한다.** 보낼 기록이 없으면 2초 간격으로 DB만 조회한다. 이때 연결이 끊겨도 별도 연결 감시는 없어 다음 발행에서야 오류를 확인할 수 있다.

한 번에 최대 50건을 기록 ID 순으로 읽는다. `accepted`를 받은 후에만 `sent_at`을 적는다. 접수 응답이나 DB 갱신에 실패하면 해당 기록부터 같은 ID로 다시 보낸다. 앞선 기록이 계속 거절되면 뒤의 발행도 지연된다. 접수는 구독자의 인수나 업무 완료를 뜻하지 않는다. 내보내기 기록은 발행 대상에서 제외하므로 `sent_at`이 비어 있어도 재전송하지 않는다.

MsgMan은 승인 범위 안에서 일부 주제만 등록할 수 있다. [TRMan의 연결 확인](https://github.com/tongmun/msgman#trman-승인과-연결-확인)은 승인 세대와 현재 직접 연결, 승인·등록한 주제 집합이 모두 일치해야 한다. 주제를 더 승인해도 PushMan은 위 네 주제만 등록한다. TRMan에서 `pushman`의 신원은 `spiffe://tongmun.com/ns/pushman/sa/pushman`이다. 관리 대상 목록은 권한 상한만 정하고, 실제 부여는 관리자 승인을 거친다. TRMan은 기존 수동 등록을 자동 인수하지 않는다. SSH 접속 성공만으로 메시지 등록 여부를 알 수 없다.

현재 배포 기준은 이 저장소의 [StatefulSet](k8s/pushman/statefulset.yaml)이다. TRMan의 공통 Deployment만으로는 SSH 키와 저장소 목록, PostgreSQL 접속 정보와 Git 서비스 설정을 구성하지 못한다. 별도 AsyncAPI 명세도 없다. TRMan을 통한 설치·승인 전환은 검증하지 않았다.

## Kubernetes에 올리기

매니페스트는 표준 자원만 쓴다. 명령은 저장소 루트에서 실행한다. 비밀 값은 매니페스트에 없고 아래 절차로 한 번만 넣는다. 빌드 확인 환경은 용골 1.1.0과 Go 1.27이다.

| 경로 | 내용 |
|---|---|
| `Dockerfile` | 이미지. `git`이 든 Alpine에 미리 빌드한 정적 실행 파일을 담고 루트가 아닌 사용자(65532)로 돈다 |
| `k8s/pushman/` | 네임스페이스 `pushman`, StatefulSet(저장소 요청 5Gi), SSH NodePort 30022, 관리용 ClusterIP 8080과 NetworkPolicy |

1. 커밋한 상태에서 이미지를 만들고, 커밋을 이름표로 붙여 클러스터가 받을 수 있는 저장소에 올린다. 이미 쓴 이름표(`0.1.0` 등)는 덮어쓰지 않는다.

```sh
yongl gen yongol artifacts
(cd artifacts/backend && go test ./... && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o pushman ./cmd/pushman)
tag=$(git rev-parse --short=12 HEAD)
docker build -t "localhost:30500/pushman:$tag" .
docker push "localhost:30500/pushman:$tag"
```

`docker push`의 마지막 줄에 나온 `digest: sha256:…`를 `k8s/pushman/kustomization.yaml`의 `images`에 적는다. `newTag` 줄을 `digest: sha256:<64자>`로 바꾼다. 다른 저장소를 쓰면 `newName`도 바꾼다. **바꾸지 않으면 새로 만든 이미지가 뜨지 않는다.** 이름표가 같으면 `apply`가 파드를 바꾸지 않고, 파드가 다시 떠도 노드에 남은 옛 `0.1.0`을 쓴다. 까닭은 [통문 README의 "이미지 만들기와 고정"](https://github.com/tongmun/tongmun#이미지-만들기와-고정)에 있다.

2. 네임스페이스를 만들고, [통문 저장소의 공용 PostgreSQL 안내](https://github.com/tongmun/tongmun/blob/main/k8s/postgres/README.md)의 "토문 하나 추가하기"를 `NAME=pushman`으로 따라 데이터베이스, 계정, Secret `pushman-db`를 만든다.

```sh
kubectl apply -f k8s/pushman/namespace.yaml
```

3. SSH 호스트 키를 만들어 Secret `pushman-ssh`에 넣는다. 값은 파이프로 바로 넣어 화면과 파일에 남기지 않는다.

```sh
openssl genpkey -algorithm ed25519 | kubectl -n pushman create secret generic pushman-ssh --from-file=host_key=/dev/stdin
```

4. [공개 키와 저장소를 등록](#공개-키와-저장소-등록)한다.
5. 올린다.

```sh
kubectl diff -k k8s/pushman
kubectl apply -k k8s/pushman
kubectl -n pushman rollout status statefulset/pushman
kubectl -n pushman get pods -l app.kubernetes.io/name=pushman -o jsonpath='{range .items[*]}{.metadata.name}{"\t"}{.spec.containers[0].image}{"\n"}{end}'
```

`diff`와 마지막 줄에 1에서 적은 다이제스트가 보여야 한다.

6. 기존 개인 토큰 방식으로 내보낼 때만 개인 토큰을 Secret `pushman-github`의 `token` 키에 넣는다. 세분화된 토큰이면 내보낼 저장소만 고르고 Contents 읽기·쓰기 권한만 준다. 아래 명령은 값을 화면과 셸 기록에 남기지 않는다.

```sh
read -rsp 'GitHub 토큰: ' t && printf '%s' "$t" | kubectl -n pushman create secret generic pushman-github --from-file=token=/dev/stdin; unset t
```

토큰은 내보낼 때마다 파일에서 읽으므로 파드를 다시 띄울 필요가 없다. Kubernetes가 새 Secret을 파드에 붙이는 데 1~2분 걸릴 수 있다. 바로 반영하려면 `kubectl -n pushman rollout restart statefulset/pushman`을 실행한다.

### 새 판으로 올리기와 되돌리기

통문, MsgMan, PushMan, MDMan을 함께 올리면 통문과 MsgMan을 먼저, MDMan을 나중에 올린다. 승인은 [위 네 주제](#msgman-연결)의 발행 그대로다. 원본 저장소는 그대로 두고 정책 표를 추가한다. 이전 판은 새 정책을 읽지 못하므로 되돌리기 전에는 반출을 멈추고 목록의 원격과 권한을 다시 점검한다.

통문에 붙던 판에서 올리면 Secret `pushman-tongmun`의 `url`과 `ca.crt`를 [MsgMan의 것](#msgman-연결)으로 먼저 바꾼다. MsgMan이 신뢰하는 CA가 발급했고 URI SAN이 승인돼 있으면 클라이언트 인증서는 그대로 쓴다. 바꾸지 않고 올리면 Git은 그대로 돌고 발행만 막힌다. 밀린 기록은 바로잡은 뒤 같은 ID로 보낸다.

1. 되돌릴 때 쓸 지금 이미지의 다이제스트를 적어 둔다.

```sh
kubectl -n pushman get pod pushman-0 -o jsonpath='{.status.containerStatuses[0].imageID}{"\n"}'
```

2. 위 1과 5를 다시 한다. 파드는 하나뿐이라 옛 파드가 내려간 뒤 새 파드가 뜬다. 그 사이 푸시와 가져오기는 실패하므로 다시 한다. Secret과 ConfigMap, 원본 저장소는 그대로다.
3. 문제가 있으면 `kustomization.yaml`의 `digest`를 앞 값으로 되돌려 다시 올린다. 급하면 `kubectl -n pushman rollout undo statefulset/pushman`으로 클러스터만 먼저 되돌린다. 새 파드가 한 번도 준비되지 못한 채 멈춰 있으면 틀을 되돌려도 StatefulSet이 그 파드를 기다린다. 그때는 되돌린 뒤 `kubectl -n pushman delete pod pushman-0`으로 파드를 다시 띄운다. 원본 저장소는 디스크에 남는다.

### 공개 키와 저장소 등록

ConfigMap `pushman-access`의 필수 파일은 두 개다. 이 둘은 접속할 때마다 읽으므로 고치면 다시 띄우지 않아도 1~2분 안에 반영된다. 관리 화면을 쓴다면 아래 명령의 생성·수정 양쪽에 `--from-file=admin-emails=<관리자 목록 파일>`도 포함한다. 이 항목은 환경변수라서 파드를 다시 띄워야 반영된다.

| 키 | 내용 |
|---|---|
| `authorized_keys` | 푸시할 수 있는 SSH 공개 키. OpenSSH의 `authorized_keys` 형식이다. 줄 끝의 설명이 기록의 `pusher`가 된다. 옵션은 읽지 않는다 |
| `repos` | 저장소 목록. 한 줄에 `이름 [내보낼 원격]`. `#` 뒤는 설명이다 |

```
# repos
tongmun/pushman https://github.com/tongmun/pushman.git
park-jun-woo/notes
```

- 이름은 영문자, 숫자, `.`, `_`, `-`로 된 한 마디 또는 `/`로 나눈 두 마디다. `.git`으로 끝날 수 없다.
- 목록에 있는 저장소만 받는다. 없던 저장소는 `/data/repos/<이름>.git`에 bare 저장소로 만든다.
- 목록에서 빼도 저장소는 지우지 않는다. 받지 않을 뿐이다.
- 원격을 적지 않고 GitHub App으로도 연결하지 않은 저장소는 내보내지 않는다. 원격 주소에 비밀번호를 적거나 `http`·`https` 주소에 `@`로 사용자나 토큰을 적으면 목록 전체를 읽지 않는다.

```sh
kubectl -n pushman create configmap pushman-access --from-file=authorized_keys=<공개 키 파일> --from-file=repos=<목록 파일>
# 고칠 때
kubectl -n pushman create configmap pushman-access --from-file=authorized_keys=<공개 키 파일> --from-file=repos=<목록 파일> --dry-run=client -o yaml | kubectl apply -f -
```

### 설정

| 환경변수 | 쓰임 |
|---|---|
| `PUSHMAN_LISTEN` | SSH를 받을 주소 |
| `PUSHMAN_DATA` | 원본 저장소를 두는 폴더. 고정 디스크여야 한다 |
| `PUSHMAN_REPOS`, `PUSHMAN_AUTHORIZED_KEYS` | 저장소 목록과 공개 키 목록 파일 |
| `PUSHMAN_HOST_KEY` | SSH 호스트 개인 키 파일 |
| `PUSHMAN_GITHUB_TOKEN_FILE` | GitHub 개인 토큰 파일. 없어도 뜬다 |
| `PUSHMAN_ADMIN_EMAILS` | 쉼표로 구분한 관리자의 이메일. 비어 있으면 SSH만 사용 |
| `PUSHMAN_GITHUB_APP_SLUG`, `PUSHMAN_GITHUB_CLIENT_ID`, `PUSHMAN_GITHUB_CALLBACK_URL` | 선택 사항인 GitHub App의 이름과 클라이언트 ID, HTTPS 콜백 주소 |
| `PUSHMAN_GITHUB_CLIENT_SECRET_FILE`, `PUSHMAN_GITHUB_PRIVATE_KEY_FILE` | GitHub App의 클라이언트 비밀과 RSA 개인 키 파일 경로 |
| `PGHOST`, `PGPORT`, `PGUSER`, `PGDATABASE`, `PGPASSFILE` | 기록을 둘 PostgreSQL |
| `TONGMUN_CLIENT_URL`, `TONGMUN_CLIENT_INSTANCE`, `TONGMUN_CLIENT_CA_FILE`, `TONGMUN_CLIENT_CERT_FILE`, `TONGMUN_CLIENT_KEY_FILE` | [MsgMan 연결](#msgman-연결). `TONGMUN_CLIENT_URL`이 없으면 접속하지 않는다 |

### 운영에서 알아 둘 것

- 파드는 하나만 돈다. 원본 저장소를 한 번에 한 파드만 쓰는 저장소 요청(ReadWriteOnce)에 두기 때문이다. 파드가 다른 노드에서 다시 떠도 저장소와 기록은 남는다.
- PostgreSQL에 닿지 않아도 SSH는 뜨고 `git fetch`는 된다. 푸시는 "기록을 남길 수 없습니다"로 거절된다.
- 내려갈 때는 새 명령을 받지 않고, 받던 푸시와 도는 내보내기를 20초까지 기다린다. 그래서 `terminationGracePeriodSeconds`를 30초보다 줄이지 않는다.
- 동시에 도는 Git은 4개까지다. 그 이상은 기다린다.
- **백업은 없다.** 저장소 요청과 PostgreSQL을 잃으면 원본 저장소와 기록이 사라진다.
- 가지 지우기와 강제 푸시는 Git의 기본값대로 받는다.
- 클라우드에서는 `k8s/pushman/service.yaml`의 `type`을 `LoadBalancer`로 바꾼다. SSH는 TCP라 Ingress로는 받지 못한다.

## 만들지 않은 것

보고 명령(`report`), 자동 내보내기, GitHub에서 직접 바뀐 것의 처리, 릴리즈, 태그 내보내기, 외부 저장소 리뷰와 보안 권고 수집, 기존 저장소 넘겨받기, 저장소 분류, NOTICE의 버전 대조, 백업.

## 검증 범위

`artifacts/backend`에서 `go test ./...`를 실행하면 임시 폴더에 SSH 서버를 띄우고 실제 `git`과 `ssh`로 다음을 검사한다. 대부분은 기록을 파일로 바꿔 끼운다. 회귀 시험은 `pushman` 실행 파일을 빌드하고 임시 PostgreSQL을 띄워 두 문을 함께 검사하며, 필요한 도구가 없으면 건너뛴다(`go test -v`에서 보인다). MsgMan은 시험이 띄우는 합성 서버로 대신하고 통문은 쓰지 않는다.

| 대상 | 검사하는 것 |
|---|---|
| 감지기 | 기준별로 걸리는 것과 걸리지 않는 것, 예시 값, 줄 번호 |
| 들어오는 문 | 중간 커밋의 비밀, 커밋 메시지의 토큰, 가지 둘 가운데 하나에 든 비밀, 거절 뒤 저장소에 남는 것이 없음, 출력과 기록에 값이 없음, 기록할 곳이 없을 때 거절 |
| 우회 길 | 대체 객체, 태그와 커밋 머리의 비밀, 파일을 바로 가리키는 태그, 긴 줄의 끝, 특수한 파일 이름 |
| 접속 | 등록되지 않은 키, 목록에 없는 저장소, 다른 명령, 가져오기 |
| 관리 화면과 API | 통문 신원·출처 확인, 권한 제한, 동시 변경 충돌, 정책 변경 기록과 반출 차단, 모의 GitHub 권한과 설치 토큰 |
| 나가는 문 | 문서가 없을 때, 판이 다를 때, NOTICE가 없거나 의존성이 빠졌을 때, 준비됐을 때, 태그의 판이 다를 때 |
| 내보내기 | 준비된 가지와 준비되지 않은 가지, 토큰이 없을 때, 토큰이 정한 상대에게만 가고 출력·기록·저장소 설정·환경에 남지 않음 |
| 내보내기의 끊김 | 원격이 받기 전과 받은 뒤에 `pushman`을 SIGKILL로 죽였을 때, 남은 푸시가 도는 동안 다시 요청했을 때, 원격이 앞서 있거나 이력이 다르거나 닿지 않을 때, 끊긴 푸시를 원격이 늦게 마칠 때의 기록과 답. 신호로 끊었을 때 Git의 자식과 잠금이 남지 않음 |
| 내려가기 | SIGTERM을 받은 뒤 받던 푸시와 도는 내보내기를 마치는 것, 멈춘 상대를 정한 시간 뒤에 끊는 것 |
| MsgMan 연결 | 실제 클라이언트가 상호 TLS로 바로 붙어 등록하고 발행하는 것, 평문과 통문 서비스의 주소를 접속 전에 막는 것, 서버의 CA와 이름이 다르거나 클라이언트 인증서의 CA·기한·URI SAN이 틀릴 때 발행하지 않는 것, 설정이 없거나 막혔을 때도 푸시를 받고 밀린 기록을 나중에 보내는 것 |
| 저장소 목록 | 못 읽을 줄이 있을 때 모두 막고, 줄과 까닭을 값 없이 로그에 적는 것 |
| 정책 | 두 문의 사안별 성립 여부 |

k3s에서 PostgreSQL에 기록하는 것과 파드를 지운 뒤 저장소와 기록이 남는 것을 따로 확인했다. 실제 MsgMan에 발행하는 것과 GitHub로 실제로 내보내는 것은 확인하지 않았다.

## 명세 위치

| 경로 | 내용 |
|---|---|
| `yongol/manifest.yaml` | 프로젝트 이름, 판, 생성 대상 |
| `yongol/cli/features.yaml`, `yongol/cli/api/opencli.yaml` | 기능과 명령(`serve`, `hook`, `export`) |
| `yongol/cli/services/push/` | 세 명령의 업무 |
| `yongol/cli/api/openapi.yaml`, `yongol/cli/services/web/` | 웹 관리 계약과 업무 |
| `yongol/cli/services/policy/` | 들어오는 문과 나가는 문의 정책 |
| `yongol/cli/custom/pkg/secretscan/` | 비밀 감지기와 예시 값 규격 |
| `yongol/cli/custom/pkg/gate/` | SSH 서버, 훅, 문서 확인, 내보내기, 기록, MsgMan 발행과 시험 |
| `yongol/cli/custom/go.mod` | 직접 의존성의 버전 |

## 라이선스

PushMan의 명세와 구현은 [MIT 라이선스](LICENSE)를 따른다. 의존성의 라이선스와 원문 위치는 [NOTICE](NOTICE)에 정리했다. 실행 파일과 이미지를 배포할 때는 실제로 포함된 모듈과 패키지의 고지도 함께 확인한다.
