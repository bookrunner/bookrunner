FROM golang:1.27.5 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /trigger ./cmd/trigger

FROM gcr.io/distroless/static:nonroot
COPY --from=build /trigger /trigger
USER 65532:65532
ENTRYPOINT ["/trigger"]
