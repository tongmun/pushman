# PushMan 이미지 (linux/amd64).
# 빌드 문맥에 미리 빌드한 정적 실행 파일 artifacts/backend/pushman이 있어야 한다.
# 만드는 법은 README의 "Kubernetes에 올리기"에 있다.
# Git이 푸시를 받고 훅(/bin/sh)을 부르므로 git이 든 이미지를 쓴다.
FROM alpine:3.21
RUN apk add --no-cache git ca-certificates
COPY artifacts/backend/pushman /usr/local/bin/pushman
USER 65532:65532
EXPOSE 2222 8080
ENTRYPOINT ["/usr/local/bin/pushman"]
CMD ["serve"]
