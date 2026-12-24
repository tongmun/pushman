# 나가는 문

받은 가지의 끝 커밋이 GitHub에 공개할 준비가 됐는지 판정한다. 준비되지 않아도 푸시는 받는다. 내보내기는 `공개 준비됨`이 성립할 때만 한다.

- `docs.read`: 판정에 쓸 파일을 모두 읽고 해석했는지
- `docs.license`: 최상위에 내용이 있는 LICENSE(또는 COPYING, UNLICENSE)가 있는지
- `docs.readme`: 최상위에 내용이 있는 README가 있는지
- `docs.depends`: 추적하는 `go.mod`(indirect 제외)나 `package.json`의 `dependencies`에 직접 의존성이 있는지
- `docs.notice`: 최상위에 내용이 있는 NOTICE가 있는지
- `docs.notice-complete`: 직접 의존성의 이름이 모두 NOTICE에 나오는지
- `docs.version-found`: 판을 적은 곳이 하나라도 있는지
- `docs.version-same`: 적힌 판이 모두 같은지

판을 읽는 곳은 `yongol/manifest.yaml`, `yongol/<앱>/api/opencli.yaml`과 `openapi.yaml`, `package.json`, `pyproject.toml`, `Cargo.toml`, README에 적힌 자기 판, 가지 끝 커밋에 붙은 태그다.

## tangdown:주제

- 이 문서는 `policy` 의 `Outgoing` 이다

## tangdown:참조

- `비교` 는 `tangstd/expression` 에서 참조한다

## tangdown:규칙

- `사실 읽음` 은 {value: 맥락["docs"]["read"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다
- `사실 못 읽음` 은 {value: 맥락["docs"]["read"]} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다
- `라이선스 미확인` 은 {value: 맥락["docs"]["license"]} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다
- `README 미확인` 은 {value: 맥락["docs"]["readme"]} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다
- `의존성 있음` 은 {value: 맥락["docs"]["depends"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다
- `NOTICE 있음` 은 {value: 맥락["docs"]["notice"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다
- `고지 다 적힘` 은 {value: 맥락["docs"]["notice-complete"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다
- `판 표기 있음` 은 {value: 맥락["docs"]["version-found"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다
- `판 표기 미확인` 은 {value: 맥락["docs"]["version-found"]} 를 기준으로 하는 `비교`.`IsNotTrue` 쓰는 규칙이다
- `판 같음` 은 {value: 맥락["docs"]["version-same"]} 를 기준으로 하는 `비교`.`IsTrue` 쓰는 규칙이다

## tangdown:사안

- `확인하지 못함` 의 경우에
  1. `사실 못 읽음` 은 일반 규칙이다
- `라이선스 없음` 의 경우에
  1. `라이선스 미확인` 은 일반 규칙이다
- `README 없음` 의 경우에
  1. `README 미확인` 은 일반 규칙이다
- `NOTICE 없음` 의 경우에
  1. `의존성 있음` 은 일반 규칙이다
  2. `NOTICE 있음` 은 예외 규칙이다
  3. `NOTICE 있음` 이면 `의존성 있음` 무효다
- `NOTICE에 빠진 의존성` 의 경우에
  1. `NOTICE 있음` 은 일반 규칙이다
  2. `고지 다 적힘` 은 예외 규칙이다
  3. `고지 다 적힘` 이면 `NOTICE 있음` 무효다
- `판 표기 없음` 의 경우에
  1. `판 표기 미확인` 은 일반 규칙이다
- `판 표기 다름` 의 경우에
  1. `판 표기 있음` 은 일반 규칙이다
  2. `판 같음` 은 예외 규칙이다
  3. `판 같음` 이면 `판 표기 있음` 무효다
- `공개 준비됨` 의 경우에
  1. `사실 읽음` 은 일반 규칙이다
  2. `라이선스 문제` 는 `라이선스 없음` 판정 쓰는 예외 규칙이다
  3. `README 문제` 는 `README 없음` 판정 쓰는 예외 규칙이다
  4. `NOTICE 문제` 는 `NOTICE 없음` 판정 쓰는 예외 규칙이다
  5. `고지 문제` 는 `NOTICE에 빠진 의존성` 판정 쓰는 예외 규칙이다
  6. `판 없음 문제` 는 `판 표기 없음` 판정 쓰는 예외 규칙이다
  7. `판 다름 문제` 는 `판 표기 다름` 판정 쓰는 예외 규칙이다
  8. `라이선스 문제` 이면 `사실 읽음` 무효다
  9. `README 문제` 이면 `사실 읽음` 무효다
  10. `NOTICE 문제` 이면 `사실 읽음` 무효다
  11. `고지 문제` 이면 `사실 읽음` 무효다
  12. `판 없음 문제` 이면 `사실 읽음` 무효다
  13. `판 다름 문제` 이면 `사실 읽음` 무효다
