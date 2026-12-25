# 원본 저장소 관리 화면.

## tangdown:주제

- 이 문서는 `web` 의 `ManagePage` 이다

## tangdown:참조

- `관리` 은 `consumer/pkg/gate` 에서 참조한다
- `response` 은 `tangstd/response` 에서 참조한다

## tangdown:업무

- `ManagePage` 을 한다면
  1. {email: 맥락["query"]["x-tongmun-email"]} 로 `관리`.`Admit` 해서 {email: 맥락["reader"]["email"]} 에 쓴다
  2. {code: 맥락["query"]["code"], state: 맥락["query"]["state"], error: 맥락["query"]["error"], error-description: 맥락["query"]["error-description"], error-uri: 맥락["query"]["error-uri"]} 로 `관리`.`Page` 해서 {content: 맥락["page"]["content"], policy: 맥락["page"]["policy"]} 에 쓴다
  3. {name: "Content-Security-Policy", value: 맥락["page"]["policy"]} 로 `response`.`Header` 한다
  4. {name: "Referrer-Policy", value: "no-referrer"} 로 `response`.`Header` 한다
  5. {content: 맥락["page"]["content"], filename: "pushman.html", content-type: "text/html; charset=utf-8", disposition: "inline"} 로 `response`.`File` 한다
