# nginx + php-fpm in one container, supervised by ct.
FROM ghcr.io/leonardoiz/ct-base-alpine:0.2
RUN apk add --no-cache nginx php84-fpm php84-session php84-posix
COPY rootfs/ /
RUN ["ct", "check"]
EXPOSE 8080
