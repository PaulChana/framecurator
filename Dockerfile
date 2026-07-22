FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod .
COPY main.go .
RUN CGO_ENABLED=0 go build -ldflags="-s -w" -o /framecurator .

FROM scratch
COPY --from=build /framecurator /framecurator
VOLUME ["/photos", "/data"]
EXPOSE 8080 8081
ENTRYPOINT ["/framecurator", \
  "-root", "/photos", \
  "-state", "/data/selection.json", \
  "-curator-addr", ":8080", \
  "-frame-addr", ":8081"]
