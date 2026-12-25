# 푸시 받기

SSH로 Git 푸시와 가져오기를 받는다. 받을지 말지의 판정은 훅이 `policy`의 정책으로 한다.

MsgMan 연결이 설정돼 있으면 남긴 기록을 통문을 거치지 않고 MsgMan에 mTLS로 직접 발행한다. 설정이 없으면 발행하지 않는다. 평문 주소와 통문 서비스의 주소는 접속하기 전에 막는다. 발행이 막히거나 끊겨도 Git은 그대로 받고, 보내지 못한 기록은 남겨 두었다가 같은 ID로 보낸다.

## tangdown:주제

- 이 문서는 `push` 의 `Serve` 이다

## tangdown:참조

- `문` 은 `consumer/pkg/gate` 에서 참조한다

## tangdown:업무

- `Serve` 를 한다면
  1. `문`.`Serve` 한다
