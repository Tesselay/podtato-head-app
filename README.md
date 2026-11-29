# The PodTatoHead Server
Podtato-head is a cloud-native application built to colorfully demonstrate delivery scenarios using different tools and services. This repository contains the PodTatoHead Application, it's manifest and a helm chart for easy deployment.

## Requirements

### Packages

- make
- docker
- docker-buildx
- aws-cli
- jq
- curl


### Application Environment Variables

To run the application with Docker, the application entry at [cmd/main.go](cmd/main.go) requires 4 variables. 3 of these are regular environment variables and should be defined within the provider. 1 is a secret and should be configured as seen in [.dev.env.json.example](.dev.env.json.example), removing the `.example` suffix after adding the respective data.

- PODTATO_COMPONENT (Public)
- PODTATO_PORT (Public)
- PODTATO_STARTUP_DELAY (Public)
- PODTATO_SECRET_MESSAGE (Private)

The go-side names, default values and some usage info are detailed in the go file.

#### AWS

The three environment variables are set inside [deploy/AWS/cf-service.yaml](cf-service.yaml) as part of the ECS task definition.

### Testing

One part of the availability testing (see [deploy/AWS/test-availability.sh](test-availability.sh)) procedure requires a token to be generated and added to [.dev.env.json.example](.dev.env.json.example). This token allows triggering runtime failures.

The token implementation is naive, there is no real structure enforced. A simple 16 bit hex token suffices.
```shell
openssl rand -hex 16
```

## Usage

### Docker
Run the [root Makefile](Makefile) bare to get a usage manual.

### Kubernetes Manifest
The Kubernetes manifest is located in the `deploy` folder. It can be deployed using `kubectl` or `kustomize`.

<!---x-release-please-start-version-->
> ```kubectl apply -f https://github.com/podtato-head/podtato-head-app/releases/download/v0.3.3/manifest.yaml```
<!---x-release-please-end-->

### Helm Chart
The Helm chart is located in the `charts` folder. It can be deployed using `helm`.

> ```helm upgrade --install --wait podtato --namespace default oci://ghcr.io/podtato-head/charts/podtato-head```
