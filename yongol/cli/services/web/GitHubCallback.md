# GitHub 승인 결과 확인

## tangdown:주제

- 이 문서는 `web` 의 `GitHubCallback` 이다

## tangdown:참조

- `관리` 은 `consumer/pkg/gate` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다

## tangdown:업무

- `GitHubCallback` 을 한다면
  1. {email: 맥락["query"]["x-tongmun-email"]} 로 `관리`.`Admit` 해서 {email: 맥락["reader"]["email"]} 에 쓴다
  2. {email: 맥락["reader"]["email"], code: 맥락["request"]["code"], state: 맥락["request"]["state"]} 로 `관리`.`GitHubCallback` 해서 {connected: 맥락["github"]["connected"]} 에 쓴다
  3. {connected: 맥락["github"]["connected"]} 로 `response`.`JSON` 한다
