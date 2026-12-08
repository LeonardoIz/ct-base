# ct-init as tini

Without services, ct-init only runs the `CMD`: it reaps zombies, forwards signals and exits with the
command's exit code.

```sh
docker build -t ct-tini .
docker run --rm -it ct-tini bash      # an interactive shell works as usual
docker run -d --name tini-demo ct-tini && time docker stop tini-demo   # stops at once, no 10 s timeout
```

To use it in an image that is not ct-base, copy the binary:

```dockerfile
COPY --from=ghcr.io/leonardoiz/ct-init:0.1 /ct-init /usr/bin/ct-init
ENTRYPOINT ["/usr/bin/ct-init"]
```
