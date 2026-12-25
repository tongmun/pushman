# 저장소별 반출 방침 변경. 내보내기는 실행하지 않는다.

## tangdown:주제

- 이 문서는 `web` 의 `SavePolicy` 이다

## tangdown:참조

- `관리` 은 `consumer/pkg/gate` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다

## tangdown:업무

- `SavePolicy` 을 한다면
  1. {email: 맥락["query"]["x-tongmun-email"]} 로 `관리`.`Admit` 해서 {email: 맥락["reader"]["email"]} 에 쓴다
  2. {email: 맥락["reader"]["email"], name: 맥락["request"]["name"], mode: 맥락["request"]["mode"], version: 맥락["request"]["version"], installation-id: 맥락["request"]["installation-id"], repository-id: 맥락["request"]["repository-id"]} 로 `관리`.`SavePolicy` 해서 {version: 맥락["result"]["version"]} 에 쓴다
  3. {version: 맥락["result"]["version"]} 로 `response`.`JSON` 한다
