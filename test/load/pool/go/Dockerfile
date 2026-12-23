# The load's Go pool client (spec 034): run as a Job in the namespace load
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -o /pool .

FROM gcr.io/distroless/static:nonroot
COPY --from=build /pool /pool
ENTRYPOINT ["/pool"]
