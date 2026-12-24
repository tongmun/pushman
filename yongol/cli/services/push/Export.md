# 내보내기

가지 하나를 저장소 목록에 정한 원격으로 내보낸다. 사람이 실행할 때만 한다. [나가는 문](../policy/Outgoing.md)의 `공개 준비됨`이 성립해야 내보낸다.

## tangdown:주제

- 이 문서는 `push` 의 `Export` 이다

## tangdown:참조

- `문` 은 `consumer/pkg/gate` 에서 참조한다

## tangdown:업무

- `Export` 를 한다면
  1. {repo: 맥락["request"]["repo"], branch: 맥락["request"]["branch"]} 로 `문`.`Export` 한다
