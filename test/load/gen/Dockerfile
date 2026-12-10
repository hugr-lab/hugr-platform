# The load generator's image (spec 020): run as Jobs in the namespace load, next to the platform
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -o /gen .

FROM gcr.io/distroless/static:nonroot
COPY --from=build /gen /gen
ENTRYPOINT ["/gen"]
