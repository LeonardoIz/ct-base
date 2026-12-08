# nginx + php-fpm in one container, supervised by ct-init.
FROM ghcr.io/leonardoiz/ct-base-alpine:0.1
RUN apk add --no-cache nginx php84-fpm php84-session php84-posix
COPY rootfs/ /
RUN ["ct-init", "check"]
EXPOSE 8080
