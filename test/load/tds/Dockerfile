# The load test's TDS clients (spec 020): run as Jobs in the namespace load, next to the platform
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -o /tds .

FROM gcr.io/distroless/static:nonroot
COPY --from=build /tds /tds
ENTRYPOINT ["/tds"]
