pipeline {
    agent none

    triggers {
        // Devel build at 3am UTC (matches GitHub Actions devel.yml) and
        // daily devel image rebuild at 4am UTC (matches docker.yml build-devel job)
        cron('0 3 * * *\n0 4 * * *')
    }

    environment {
        PROJECT_NAME = 'api'
        TMPDIR = '/tmp'
        // Frozen forever, even across a project rename — never change after first-time setup
        INTERNAL_NAME = 'api'
        PROJECT_ORG = 'apimgr'
        PROJECT_TMP_DIR = "/tmp/${PROJECT_ORG}/${INTERNAL_NAME}"
        GO_CACHE = "${PROJECT_TMP_DIR}/go/mod"
        GO_BUILD = "${PROJECT_TMP_DIR}/go/build"
        BINDIR = "${PROJECT_TMP_DIR}/go/bin"
        RELDIR = "${PROJECT_TMP_DIR}/go/release"

        // =========================================================================
        // GIT PROVIDER CONFIGURATION
        // Uncomment ONE block below based on your git hosting platform
        // =========================================================================

        // ----- GITHUB (default) -----
        GIT_FQDN = 'github.com'
        // Jenkins credentials ID
        GIT_TOKEN = credentials('github-token')
        REGISTRY = "ghcr.io/${PROJECT_ORG}/${INTERNAL_NAME}"
        DOCS_URL = "https://apimgr.github.io/api/"

        // ----- GITEA / FORGEJO (self-hosted) -----
        // GIT_FQDN = 'git.example.com'  // Your Gitea/Forgejo domain
        // GIT_TOKEN = credentials('gitea-token')  // Jenkins credentials ID
        // REGISTRY = "${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}"

        // ----- GITLAB (gitlab.com or self-hosted) -----
        // GIT_FQDN = 'gitlab.com'  // or your self-hosted GitLab domain
        // GIT_TOKEN = credentials('gitlab-token')  // Jenkins credentials ID
        // REGISTRY = "registry.${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}"

        // ----- DOCKER HUB OR ANOTHER THIRD-PARTY REGISTRY -----
        // Keep the provider block above; optionally set these values to copy
        // the same published tags to another registry.
        // DOCKER_USERNAME = 'registry-user'
        // DOCKER_REGISTRY = 'docker.io'  // Optional; defaults to docker.io
        // DOCKER_ORG = 'registry-namespace'  // Optional; defaults to username
        // Add a Secret text credential with ID DOCKER_TOKEN.

        // =========================================================================
    }

    stages {
        stage('Setup') {
            agent { label 'amd64' }
            steps {
                script {
                    env.BUILD_NODE = env.NODE_NAME
                    // Determine build type and version
                    if (env.TAG_NAME) {
                        // Release build (tag push) - matches release.yml
                        env.BUILD_TYPE = 'release'
                        env.VERSION = env.TAG_NAME.replaceFirst('^v', '')
                    } else if (env.BRANCH_NAME == 'beta') {
                        // Beta build - matches beta.yml
                        env.BUILD_TYPE = 'beta'
                        env.VERSION = sh(script: 'date -u +"%Y%m%d%H%M%S"', returnStdout: true).trim() + '-beta'
                    } else if (env.BRANCH_NAME == 'main' || env.BRANCH_NAME == 'master') {
                        // Devel build - matches devel.yml
                        // Daily identity is the commit being built, not a timestamp
                        env.BUILD_TYPE = 'devel'
                        env.VERSION = sh(script: 'git rev-parse --short=7 HEAD', returnStdout: true).trim()
                    } else {
                        // Other branches - dev build
                        env.BUILD_TYPE = 'dev'
                        env.VERSION = sh(script: 'date -u +"%Y%m%d%H%M%S"', returnStdout: true).trim() + '-dev'
                    }
                    env.COMMIT_ID = sh(script: 'git rev-parse --short=7 HEAD', returnStdout: true).trim()
                    env.BUILD_EPOCH = sh(script: 'date -u +%s', returnStdout: true).trim()
                    env.BUILD_DATE = sh(script: "date -u -d @${env.BUILD_EPOCH} +\"%Y-%m-%dT%H:%M:%SZ\"", returnStdout: true).trim()
                    // OFFICIAL_SITE (optional): site.txt wins; otherwise use Jenkins credentials or leave empty
                    // Never guess or assume - must be explicitly defined by user
                    env.OFFICIAL_SITE = sh(script: '[ -f site.txt ] && head -n 1 site.txt || echo "${OFFICIAL_SITE:-}"', returnStdout: true).trim()
                    if (env.OFFICIAL_SITE) {
                        try {
                            def siteUri = new java.net.URI(env.OFFICIAL_SITE)
                            if (!siteUri.isAbsolute() || !(siteUri.scheme in ['http', 'https']) || !siteUri.host) {
                                error('OFFICIAL_SITE must be a valid http:// or https:// URL')
                            }
                        } catch (java.net.URISyntaxException ignored) {
                            error('OFFICIAL_SITE must be a valid http:// or https:// URL')
                        }
                    }
                    env.LDFLAGS = "-s -w -X 'main.Version=${env.VERSION}' -X 'main.CommitID=${env.COMMIT_ID}' -X 'main.BuildEpoch=${env.BUILD_EPOCH}' -X 'main.OfficialSite=${env.OFFICIAL_SITE}'"
                    env.HAS_CLI = sh(script: '[ -d src/client ] && echo true || echo false', returnStdout: true).trim()
                    env.PROJECT_RUN_DIR = sh(script: 'mkdir -p "${PROJECT_TMP_DIR}/runs" && mktemp -d "${PROJECT_TMP_DIR}/runs/${INTERNAL_NAME}-XXXXXX"', returnStdout: true).trim()
                    env.BINDIR = "${env.PROJECT_RUN_DIR}/go/bin"
                    env.RELDIR = "${env.PROJECT_RUN_DIR}/go/release"
                }
                sh 'mkdir -p "${BINDIR}" "${RELDIR}" "${GO_CACHE}" "${GO_BUILD}"'
                echo "Build type: ${BUILD_TYPE}, Version: ${VERSION}"
            }
        }

        stage('Build Server') {
            parallel {
                // Linux
                stage('Linux AMD64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-linux-amd64 ./src"
                        '''
                    }
                }
                stage('Linux ARM64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-linux-arm64 ./src"
                        '''
                    }
                }
                // Darwin (macOS)
                stage('Darwin AMD64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-darwin-amd64 ./src"
                        '''
                    }
                }
                stage('Darwin ARM64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-darwin-arm64 ./src"
                        '''
                    }
                }
                // Windows
                stage('Windows AMD64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-windows-amd64.exe ./src"
                        '''
                    }
                }
                stage('Windows ARM64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-windows-arm64.exe ./src"
                        '''
                    }
                }
                // FreeBSD
                stage('FreeBSD AMD64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=freebsd \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-freebsd-amd64 ./src"
                        '''
                    }
                }
                stage('FreeBSD ARM64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=freebsd \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-freebsd-arm64 ./src"
                        '''
                    }
                }
            }
        }

        // CLI builds - only if src/client/ exists (matches GitHub Actions)
        stage('Build CLI') {
            when {
                expression { env.HAS_CLI == 'true' }
            }
            parallel {
                stage('CLI Linux AMD64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-cli-linux-amd64 ./src/client"
                        '''
                    }
                }
                stage('CLI Linux ARM64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=linux \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-cli-linux-arm64 ./src/client"
                        '''
                    }
                }
                stage('CLI Darwin AMD64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-cli-darwin-amd64 ./src/client"
                        '''
                    }
                }
                stage('CLI Darwin ARM64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=darwin \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-cli-darwin-arm64 ./src/client"
                        '''
                    }
                }
                stage('CLI Windows AMD64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-cli-windows-amd64.exe ./src/client"
                        '''
                    }
                }
                stage('CLI Windows ARM64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=windows \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-cli-windows-arm64.exe ./src/client"
                        '''
                    }
                }
                stage('CLI FreeBSD AMD64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=freebsd \
                                -e GOARCH=amd64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-cli-freebsd-amd64 ./src/client"
                        '''
                    }
                }
                stage('CLI FreeBSD ARM64') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                                -v ${WORKSPACE}:/app \
                                -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                                -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                                -v ${GO_BUILD}:/usr/local/share/go/cache \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                -e GOOS=freebsd \
                                -e GOARCH=arm64 \
                                casjaysdev/go:latest \
                                sh -c "go generate ./src/swagger && go build -buildvcs=false -trimpath -ldflags \"${LDFLAGS}\" -o ${BINDIR}/${PROJECT_NAME}-cli-freebsd-arm64 ./src/client"
                        '''
                    }
                }
            }
        }

        stage('Test') {
            agent { label "${env.BUILD_NODE}" }
            steps {
                sh '''
                    mkdir -p "$PROJECT_TMP_DIR/runs" "$GO_CACHE" "$GO_BUILD"
                    COVDIR="$(mktemp -d "$PROJECT_TMP_DIR/runs/${INTERNAL_NAME}-XXXXXX")"
                    trap 'rm -r -- "$COVDIR"' EXIT
                    mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                    docker run --rm \
                        --name "${PROJECT_NAME}-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')" \
                        -v "$WORKSPACE:/app" \
                        -v "$PROJECT_TMP_DIR:$PROJECT_TMP_DIR" \
                        -v "$COVDIR:/cov" \
                        -v "$GO_CACHE:/usr/local/share/go/pkg/mod" \
                        -v "$GO_BUILD:/usr/local/share/go/cache" \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -w /app \
                        -e CGO_ENABLED=0 \
                        -e XDG_CACHE_HOME=/usr/local/share/go/cache \
                        casjaysdev/go:latest \
                        sh -c 'go generate ./src/swagger && mkdir -p /cov/data && TMPDIR=/cov go test -v -cover ./... -args -test.gocoverdir=/cov/data && go tool covdata textfmt -i=/cov/data -o=/cov/coverage.out && PCT=$(go tool cover -func=/cov/coverage.out | awk '\''/^total:/ {gsub("%","",$3); print int($3)}'\'') && echo "Coverage: $PCT%" && test "$PCT" -ge 60'
                '''
            }
        }

        stage('Security') {
            parallel {
                stage('Secret scan') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            if [ -n "${GIT_PREVIOUS_COMMIT:-}" ] && git cat-file -e "${GIT_PREVIOUS_COMMIT}^{commit}" 2>/dev/null; then
                                docker run --rm -v "$WORKSPACE:/repo:ro" -w /repo trufflesecurity/trufflehog:3.95.9@sha256:59b244249d1a1aef4baa24fe73d3c931616264482580d806d77f6c74d26b3e42 \
                                    git file://. --since-commit "$GIT_PREVIOUS_COMMIT" \
                                    --results=verified,unknown \
                                    --exclude-paths=.github/trufflehog-exclude.txt --fail
                            else
                                docker run --rm -v "$WORKSPACE:/repo:ro" -w /repo trufflesecurity/trufflehog:3.95.9@sha256:59b244249d1a1aef4baa24fe73d3c931616264482580d806d77f6c74d26b3e42 \
                                    git file://. --results=verified \
                                    --exclude-paths=.github/trufflehog-exclude.txt --fail
                            fi
                        '''
                    }
                }
                stage('Workflow policy') {
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            bad=$(grep -RnE '^[[:space:]]*uses:' .github/ .gitea/ .forgejo/ 2>/dev/null | grep -vE '@[0-9a-f]{40}([[:space:]]|$)' || true)
                            if [ -n "$bad" ]; then echo "unpinned actions found:"; echo "$bad"; exit 1; fi
                        '''
                    }
                }
                stage('Vulnerability scan') {
                    when { expression { fileExists('go.sum') } }
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                            docker run --rm \
                                -v "$WORKSPACE:/app" \
                                -v "$PROJECT_TMP_DIR:$PROJECT_TMP_DIR" \
                                -v "${GO_CACHE}:/usr/local/share/go/pkg/mod" \
                                -v "${GO_BUILD}:/usr/local/share/go/cache" \
                                -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                                -e GOCACHE=/usr/local/share/go/cache \
                                -w /app \
                                -e CGO_ENABLED=0 \
                                casjaysdev/go:latest sh -c "go generate ./src/swagger && govulncheck ./..."
                        '''
                    }
                }
                stage('Image scan') {
                    when { expression { fileExists('docker/Dockerfile') } }
                    agent { label "${env.BUILD_NODE}" }
                    steps {
                        sh '''
                            docker build -t local/scan-target:ci -f docker/Dockerfile .
                            ./tests/check_image.sh local/scan-target:ci
                            docker run --rm -v /var/run/docker.sock:/var/run/docker.sock aquasec/trivy:0.70.0@sha256:be1190afcb28352bfddc4ddeb71470835d16462af68d310f9f4bca710961a41e \
                                image --exit-code 1 --severity CRITICAL,HIGH local/scan-target:ci
                        '''
                    }
                    post {
                        always {
                            sh 'docker rmi local/scan-target:ci || true'
                        }
                    }
                }
            }
        }

        // Stable Release - matches release.yml (tag push only)
        stage('Release: Stable') {
            agent { label "${env.BUILD_NODE}" }
            when {
                expression { env.BUILD_TYPE == 'release' }
            }
            steps {
                sh '''
                    echo "${VERSION}" > ${RELDIR}/version.txt

                    for f in ${BINDIR}/${PROJECT_NAME}-*; do
                        [ -f "$f" ] || continue
                        cp "$f" ${RELDIR}/
                    done

                    tar --exclude='.git' --exclude='.github' --exclude='.gitea' \
                        --exclude='.forgejo' --exclude='binaries' --exclude='releases' \
                        --exclude='*.tar.gz' \
                        -czf ${RELDIR}/${PROJECT_NAME}-${VERSION}-source.tar.gz .
                '''
                // SBOM tooling lives in the build image - never install it on the agent
                sh '''
                    mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                    docker run --rm \
                        --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -w /app \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -e GOFLAGS=-buildvcs=false \
                        casjaysdev/go:latest \
                        cyclonedx-gomod mod -json -output "${RELDIR}/${PROJECT_NAME}-${VERSION}-sbom.cdx.json"
                '''
                sh '''
                    cd ${RELDIR}
                    FILES="$(find . -maxdepth 1 -type f ! -name sha256.txt ! -name sha512.txt -printf '%f\n' | sort)"
                    sha256sum $FILES > sha256.txt
                    sha512sum $FILES > sha512.txt
                '''
                sh 'mkdir -p "${WORKSPACE}/binaries" && cp -a "${RELDIR}/." "${WORKSPACE}/binaries/"'
                archiveArtifacts artifacts: 'binaries/*', fingerprint: true
            }
        }

        // Beta Release - matches beta.yml (beta branch only)
        stage('Release: Beta') {
            agent { label "${env.BUILD_NODE}" }
            when {
                expression { env.BUILD_TYPE == 'beta' }
            }
            steps {
                sh '''
                    echo "${VERSION}" > ${RELDIR}/version.txt

                    for f in ${BINDIR}/${PROJECT_NAME}-*; do
                        [ -f "$f" ] || continue
                        cp "$f" ${RELDIR}/
                    done

                    tar --exclude='.git' --exclude='.github' --exclude='.gitea' --exclude='.forgejo' --exclude='binaries' --exclude='releases' --exclude='*.tar.gz' -czf ${RELDIR}/${PROJECT_NAME}-${VERSION}-source.tar.gz .
                '''
                // SBOM tooling lives in the build image - never install it on the agent
                sh '''
                    mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                    docker run --rm \
                        --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -w /app \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -e GOFLAGS=-buildvcs=false \
                        casjaysdev/go:latest \
                        cyclonedx-gomod mod -json -output "${RELDIR}/${PROJECT_NAME}-${VERSION}-sbom.cdx.json"
                '''
                sh '''
                    cd ${RELDIR}
                    FILES="$(find . -maxdepth 1 -type f ! -name sha256.txt ! -name sha512.txt -printf '%f\n' | sort)"
                    sha256sum $FILES > sha256.txt
                    sha512sum $FILES > sha512.txt
                '''
                sh 'mkdir -p "${WORKSPACE}/binaries" && cp -a "${RELDIR}/." "${WORKSPACE}/binaries/"'
                archiveArtifacts artifacts: 'binaries/*', fingerprint: true
            }
        }

        // Devel Release - matches devel.yml (main/master + scheduled)
        stage('Release: Devel') {
            agent { label "${env.BUILD_NODE}" }
            when {
                expression { env.BUILD_TYPE == 'devel' }
            }
            steps {
                sh '''
                    echo "${VERSION}" > ${RELDIR}/version.txt

                    for f in ${BINDIR}/${PROJECT_NAME}-*; do
                        [ -f "$f" ] || continue
                        cp "$f" ${RELDIR}/
                    done

                    tar --exclude='.git' --exclude='.github' --exclude='.gitea' \
                        --exclude='.forgejo' --exclude='binaries' --exclude='releases' \
                        --exclude='*.tar.gz' \
                        -czf ${RELDIR}/${PROJECT_NAME}-${VERSION}-source.tar.gz .
                '''
                // SBOM tooling lives in the build image - never install it on the agent
                sh '''
                    mkdir -p "$BINDIR" "$RELDIR" "$GO_CACHE" "$GO_BUILD"
                    docker run --rm \
                        --name "${PROJECT_NAME}-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
                        -v ${WORKSPACE}:/app \
                        -v ${PROJECT_TMP_DIR}:${PROJECT_TMP_DIR} \
                        -v ${GO_CACHE}:/usr/local/share/go/pkg/mod \
                        -v ${GO_BUILD}:/usr/local/share/go/cache \
                        -w /app \
                        -e GOMODCACHE=/usr/local/share/go/pkg/mod \
                        -e GOCACHE=/usr/local/share/go/cache \
                        -e GOFLAGS=-buildvcs=false \
                        casjaysdev/go:latest \
                        cyclonedx-gomod mod -json -output "${RELDIR}/${PROJECT_NAME}-${VERSION}-sbom.cdx.json"
                '''
                sh '''
                    cd ${RELDIR}
                    FILES="$(find . -maxdepth 1 -type f ! -name sha256.txt ! -name sha512.txt -printf '%f\n' | sort)"
                    sha256sum $FILES > sha256.txt
                    sha512sum $FILES > sha512.txt
                '''
                sh 'mkdir -p "${WORKSPACE}/binaries" && cp -a "${RELDIR}/." "${WORKSPACE}/binaries/"'
                archiveArtifacts artifacts: 'binaries/*', fingerprint: true
            }
        }

        // Docker - matches docker.yml (main branch and version/beta tags)
        stage('Docker') {
            agent { label "${env.BUILD_NODE}" }
            when {
                anyOf {
                    branch 'main'
                    expression {
                        def tag = env.TAG_NAME ?: ''
                        tag ==~ /^v\d+\.\d+\.\d+$/ || tag ==~ /^\d{14}-beta$/
                    }
                }
            }
            steps {
                script {
                    def tags = "-t ${REGISTRY}:${COMMIT_ID}"

                    if (env.BUILD_TYPE == 'release') {
                        // Release tag - version, latest, YYMM
                        def yymm = new Date().format('yyMM')
                        tags += " -t ${REGISTRY}:${VERSION}"
                        tags += " -t ${REGISTRY}:latest"
                        tags += " -t ${REGISTRY}:${yymm}"
                    } else if (env.BUILD_TYPE == 'beta') {
                        // Beta branch - beta
                        tags += " -t ${REGISTRY}:beta"
                    }
                    // else: all other branches get only the {commit_id} tag
                    // above — :devel is built separately by the "Docker: Devel"
                    // stage below, never by this stage

                    // Login to container registry
                    // Works with: ghcr.io, registry.gitlab.com, gitea/forgejo, docker.io
                    sh """
                        echo "\${GIT_TOKEN}" | docker login ${REGISTRY.split('/')[0]} -u ${PROJECT_ORG} --password-stdin
                    """

                    // Build multi-arch with OCI labels and manifest annotations
                    sh """
                        docker buildx create --name ${PROJECT_NAME}-builder --use 2>/dev/null || docker buildx use ${PROJECT_NAME}-builder
                        docker buildx build \
                            -f docker/Dockerfile \
                            --platform linux/amd64,linux/arm64 \
                            --build-arg VERSION="${VERSION}" \
                            --build-arg COMMIT_ID="${COMMIT_ID}" \
                            --build-arg BUILD_DATE="${BUILD_DATE}" \
                            --build-arg BUILD_EPOCH="${BUILD_EPOCH}" \
                            --build-arg OFFICIAL_SITE="${OFFICIAL_SITE}" \
                            --label "org.opencontainers.image.vendor=${PROJECT_ORG}" \
                            --label "org.opencontainers.image.authors=${PROJECT_ORG}" \
                            --label "org.opencontainers.image.title=${PROJECT_NAME}" \
                            --label "org.opencontainers.image.base.name=${PROJECT_NAME}" \
                            --label "org.opencontainers.image.description=${PROJECT_NAME} - standard image (alpine)" \
                            --label "org.opencontainers.image.licenses=MIT" \
                            --label "org.opencontainers.image.version=${VERSION}" \
                            --label "org.opencontainers.image.created=${BUILD_DATE}" \
                            --label "org.opencontainers.image.revision=${COMMIT_ID}" \
                            --label "org.opencontainers.image.schema-version=${VERSION}" \
                            --label "org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --label "org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --label "org.opencontainers.image.documentation=${DOCS_URL}" \
                            --label "org.opencontainers.image.vcs-type=Git" \
                            --label "com.github.containers.toolbox=false" \
                            --annotation "manifest:org.opencontainers.image.vendor=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.authors=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.title=${PROJECT_NAME}" \
                            --annotation "manifest:org.opencontainers.image.base.name=${PROJECT_NAME}" \
                            --annotation "manifest:org.opencontainers.image.description=${PROJECT_NAME} - standard image (alpine)" \
                            --annotation "manifest:org.opencontainers.image.licenses=MIT" \
                            --annotation "manifest:org.opencontainers.image.version=${VERSION}" \
                            --annotation "manifest:org.opencontainers.image.created=${BUILD_DATE}" \
                            --annotation "manifest:org.opencontainers.image.revision=${COMMIT_ID}" \
                            --annotation "manifest:org.opencontainers.image.schema-version=${VERSION}" \
                            --annotation "manifest:org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.documentation=${DOCS_URL}" \
                            --annotation "manifest:org.opencontainers.image.vcs-type=Git" \
                            --annotation "manifest:com.github.containers.toolbox=false" \
                            ${tags} \
                            --push \
                            .
                    """
                    sh "docker pull ${REGISTRY}:${COMMIT_ID} && ./tests/check_image.sh ${REGISTRY}:${COMMIT_ID}"
                    if (env.DOCKER_USERNAME) {
                        withCredentials([string(credentialsId: 'DOCKER_TOKEN', variable: 'DOCKER_TOKEN')]) {
                            sh """
                                printf '%s' "\$DOCKER_TOKEN" | docker login "\${DOCKER_REGISTRY:-docker.io}" -u "\$DOCKER_USERNAME" --password-stdin
                                DEST="\$(printf '%s' "\${DOCKER_REGISTRY:-docker.io}/\${DOCKER_ORG:-\$DOCKER_USERNAME}/${INTERNAL_NAME}" | tr '[:upper:]' '[:lower:]')"
                                for ref in ${tags}; do [ "\$ref" = -t ] || docker buildx imagetools create -t "\$DEST:\${ref##*:}" "\$ref"; done
                            """
                        }
                    }
                }
            }
        }

        // Docker Devel - matches docker.yml build-devel job (main pushes and daily cron)
        stage('Docker: Devel') {
            agent { label "${env.BUILD_NODE}" }
            when {
                branch 'main'
            }
            steps {
                script {
                    // Runs on every push (this pipeline's global cron trigger above
                    // also fires it daily) and always builds Dockerfile.dev with a
                    // single static :devel tag - MODE=devel is baked into
                    // Dockerfile.dev via ENV, no extra build-arg needed here.
                    sh """
                        echo "\${GIT_TOKEN}" | docker login ${REGISTRY.split('/')[0]} -u ${PROJECT_ORG} --password-stdin
                    """

                    sh """
                        docker buildx create --name ${PROJECT_NAME}-devel-builder --use 2>/dev/null || docker buildx use ${PROJECT_NAME}-devel-builder
                        docker buildx build \
                            -f docker/Dockerfile.dev \
                            --platform linux/amd64,linux/arm64 \
                            --build-arg VERSION=devel \
                            --build-arg COMMIT_ID="${COMMIT_ID}" \
                            --build-arg BUILD_DATE="${BUILD_DATE}" \
                            --build-arg BUILD_EPOCH="${BUILD_EPOCH}" \
                            --build-arg OFFICIAL_SITE="${OFFICIAL_SITE}" \
                            --label "org.opencontainers.image.vendor=${PROJECT_ORG}" \
                            --label "org.opencontainers.image.authors=${PROJECT_ORG}" \
                            --label "org.opencontainers.image.title=${PROJECT_NAME}" \
                            --label "org.opencontainers.image.base.name=${PROJECT_NAME}" \
                            --label "org.opencontainers.image.description=${PROJECT_NAME} - development image (alpine, debug mode)" \
                            --label "org.opencontainers.image.licenses=MIT" \
                            --label "org.opencontainers.image.version=devel" \
                            --label "org.opencontainers.image.created=${BUILD_DATE}" \
                            --label "org.opencontainers.image.revision=${COMMIT_ID}" \
                            --label "org.opencontainers.image.schema-version=devel" \
                            --label "org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --label "org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --label "org.opencontainers.image.documentation=${DOCS_URL}" \
                            --label "org.opencontainers.image.vcs-type=Git" \
                            --label "com.github.containers.toolbox=false" \
                            --annotation "manifest:org.opencontainers.image.vendor=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.authors=${PROJECT_ORG}" \
                            --annotation "manifest:org.opencontainers.image.title=${PROJECT_NAME}" \
                            --annotation "manifest:org.opencontainers.image.base.name=${PROJECT_NAME}" \
                            --annotation "manifest:org.opencontainers.image.description=${PROJECT_NAME} - development image (alpine, debug mode)" \
                            --annotation "manifest:org.opencontainers.image.licenses=MIT" \
                            --annotation "manifest:org.opencontainers.image.version=devel" \
                            --annotation "manifest:org.opencontainers.image.created=${BUILD_DATE}" \
                            --annotation "manifest:org.opencontainers.image.revision=${COMMIT_ID}" \
                            --annotation "manifest:org.opencontainers.image.schema-version=devel" \
                            --annotation "manifest:org.opencontainers.image.url=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.source=https://${GIT_FQDN}/${PROJECT_ORG}/${INTERNAL_NAME}" \
                            --annotation "manifest:org.opencontainers.image.documentation=${DOCS_URL}" \
                            --annotation "manifest:org.opencontainers.image.vcs-type=Git" \
                            --annotation "manifest:com.github.containers.toolbox=false" \
                            -t ${REGISTRY}:devel \
                            --push \
                            .
                    """
                    sh "docker pull ${REGISTRY}:devel && ./tests/check_image.sh ${REGISTRY}:devel"
                    if (env.DOCKER_USERNAME) {
                        withCredentials([string(credentialsId: 'DOCKER_TOKEN', variable: 'DOCKER_TOKEN')]) {
                            sh """
                                printf '%s' "\$DOCKER_TOKEN" | docker login "\${DOCKER_REGISTRY:-docker.io}" -u "\$DOCKER_USERNAME" --password-stdin
                                DEST="\$(printf '%s' "\${DOCKER_REGISTRY:-docker.io}/\${DOCKER_ORG:-\$DOCKER_USERNAME}/${INTERNAL_NAME}" | tr '[:upper:]' '[:lower:]')"
                                docker buildx imagetools create -t "\$DEST:devel" "${REGISTRY}:devel"
                            """
                        }
                    }
                }
            }
        }

    }

    post {
        always {
            script {
                if (env.PROJECT_RUN_DIR && env.BUILD_NODE) {
                    node(env.BUILD_NODE) {
                        sh 'rm -r -- "$PROJECT_RUN_DIR"'
                    }
                }
            }
            cleanWs()
        }
    }
}
