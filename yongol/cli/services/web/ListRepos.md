# 등록된 저장소의 정책과 최근 기록.

## tangdown:주제

- 이 문서는 `web` 의 `ListRepos` 이다

## tangdown:참조

- `관리` 은 `consumer/pkg/gate` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다

## tangdown:업무

- `ListRepos` 을 한다면
  1. {email: 맥락["query"]["x-tongmun-email"]} 로 `관리`.`Admit` 해서 {email: 맥락["reader"]["email"]} 에 쓴다
  2. `관리`.`ListRepos` 해서 {repos: 맥락["result"]["repos"]} 에 쓴다
  3. {repos: 맥락["result"]["repos"]} 로 `response`.`JSON` 한다
