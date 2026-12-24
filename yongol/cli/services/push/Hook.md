# Git 훅

원본 저장소의 `pre-receive`와 `post-receive`가 부른다. `pre-receive`는 [들어오는 문](../policy/Incoming.md), `post-receive`는 [나가는 문](../policy/Outgoing.md)의 정책으로 판정한다.

## tangdown:주제

- 이 문서는 `push` 의 `Hook` 이다

## tangdown:참조

- `문` 은 `consumer/pkg/gate` 에서 참조한다

## tangdown:업무

- `Hook` 을 한다면
  1. {name: 맥락["request"]["name"]} 으로 `문`.`Hook` 한다
