# GitHub 설치와 저장소 조회

## tangdown:주제

- 이 문서는 `web` 의 `GitHubList` 이다

## tangdown:참조

- `관리` 은 `consumer/pkg/gate` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다

## tangdown:업무

- `GitHubList` 을 한다면
  1. {email: 맥락["query"]["x-tongmun-email"]} 로 `관리`.`Admit` 해서 {email: 맥락["reader"]["email"]} 에 쓴다
  2. {email: 맥락["reader"]["email"]} 로 `관리`.`GitHubList` 해서 {enabled: 맥락["github"]["enabled"], install-url: 맥락["github"]["install-url"], connected: 맥락["github"]["connected"], installations: 맥락["github"]["installations"]} 에 쓴다
  3. {enabled: 맥락["github"]["enabled"], install_url: 맥락["github"]["install-url"], connected: 맥락["github"]["connected"], installations: 맥락["github"]["installations"]} 로 `response`.`JSON` 한다
