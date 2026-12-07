#!/bin/bash

GREEN=$(tput setaf 2)
CYAN=$(tput setaf 6)
YELLOW=$(tput setaf 3)
RED=$(tput setaf 1)
NORMAL=$(tput sgr0)
BOLD=$(tput bold)

ENV_FILE=".env"

check_command() {
    if ! command -v "$1" &> /dev/null; then
        echo "${RED}❌ Error:${NORMAL} ${BOLD}$1${NORMAL} is not installed."
        return 1
    else
        echo "${GREEN}✅ $1 is installed.${NORMAL}"
        return 0
    fi
}

ask_yes_no() {
    while true; do
        read -p "${YELLOW}👉 $1 [y/N]: ${NORMAL}" yn </dev/tty
        yn=${yn:-N}
        case $yn in
            [Yy]*) return 0;;
            [Nn]*) return 1;;
            *) echo "${RED}⚠️  Please answer yes (y) or no (n).${NORMAL}";;
        esac
    done
}

# ENV_TMP is global so the EXIT trap removes it when the run stops halfway: it holds the secrets.
ENV_TMP=""
trap '[ -n "$ENV_TMP" ] && rm -f "$ENV_TMP"' EXIT

# Sets $1 to $2 in the .env file and keeps every other line. Writes a new file next to it and
# moves it in place only when every write passed, so a failure never empties .env. The file holds
# secrets, so only its owner can read it.
set_env_var() {
    if ! ENV_TMP=$(mktemp "${ENV_FILE}.XXXXXX"); then
        echo "${RED}❌ Could not create a file next to ${ENV_FILE}.${NORMAL}"
        exit 1
    fi
    # grep exits 1 when it keeps no line, which is fine, and 2 when it cannot read the file
    if ! { { grep -v "^$1=" "$ENV_FILE"; [ $? -le 1 ] && echo "$1=$2"; } > "$ENV_TMP" && chmod 600 "$ENV_TMP" && mv "$ENV_TMP" "$ENV_FILE"; }; then
        rm -f "$ENV_TMP"
        echo "${RED}❌ Could not write $1 to ${ENV_FILE}. The file did not change.${NORMAL}"
        exit 1
    fi
    ENV_TMP=""
}

# Sets $1 to $2 random bytes, as hex. Stops when openssl fails, so a secret is never empty.
set_new_secret() {
    local value
    if ! value=$(openssl rand -hex "$2") || [ -z "$value" ]; then
        echo "${RED}❌ openssl could not generate $1.${NORMAL}"
        exit 1
    fi
    set_env_var "$1" "$value"
}

# True when $1 is in the .env file, also as `export $1=` or after spaces, as compose reads it.
# A value set only in the shell is saved to the file first, so a later `docker compose` from
# another shell has it too.
env_var_saved() {
    grep -qE "^[[:space:]]*(export[[:space:]]+)?$1=." "$ENV_FILE" && return 0
    [ -n "${!1}" ] || return 1
    set_env_var "$1" "${!1}"
}

spinner() {
  local pid=$1
  local delay=0.1
  local spinstr='|/-\'
  echo -n " "

  while ps -p "$pid" &>/dev/null; do
    local temp=${spinstr#?}
    printf " [%c]  " "$spinstr"
    local spinstr=$temp${spinstr%"$temp"}
    sleep $delay
    printf "\b\b\b\b\b\b"
  done
  printf "    \b\b\b\b"
}

echo "${CYAN}${BOLD}"
echo "============================="
echo "🚀 Lago Docker Deployments 🚀"
echo "=============================${NORMAL}"
echo ""

echo "${CYAN}${BOLD}🔍 Checking Dependencies...${NORMAL}"
check_command docker || MISSING_DOCKER=true
check_command docker-compose || check_command "docker compose" || MISSING_DOCKER_COMPOSE=true
check_command openssl || MISSING_OPENSSL=true

if [[ "$MISSING_DOCKER" = true || "$MISSING_DOCKER_COMPOSE" = true || "$MISSING_OPENSSL" = true ]]; then
    echo "${YELLOW}⚠️ Please install missing dependencies:${NORMAL}"

    if [ "$MISSING_DOCKER" = true ]; then
        echo "👉 Docker: https://docs.docker.com/get-docker/"
    fi

    if [ "$MISSING_DOCKER_COMPOSE" = true ]; then
        echo "👉 Docker Compose: https://docs.docker.com/compose/install/"
    fi

    if [ "$MISSING_OPENSSL" = true ]; then
        echo "👉 OpenSSL: it generates the secrets of the install"
    fi
fi

echo ""

check_and_stop_containers(){
    containers_to_check=("lago-quickstart")

    for container in "${containers_to_check[@]}"; do
        if [ "$(docker ps -q -f name="^/${container}$")" ]; then
            echo "${YELLOW}⚠️  Detected running container: ${BOLD}$container${NORMAL}"

            if ask_yes_no "Do you want to stop ${BOLD}${container}${NORMAL}?"; then
                echo -n "${CYAN}⏳ Stopping ${container}...${NORMAL}"

                (docker stop "$container" &>/dev/null) &
                spinner $!

                echo "${GREEN}✅ done.${NORMAL}"

                if ask_yes_no "Do you want to remove ${BOLD}${container}${NORMAL}?"; then
                    echo -n "${CYAN}⏳ Deleting ${container}...${NORMAL}"

                    (docker rm "$container" &>/dev/null) &
                    spinner $!

                    echo "${GREEN}✅ done.${NORMAL}"
                fi
            else
                echo "${RED}⚠️ Please manually stop ${container} before proceeding.${NORMAL}"
                exit 1
            fi
        fi
    done

    compose_projects=("lago-local" "lago-light" "lago-production")
    for project in "${compose_projects[@]}"; do
        running_services=$(docker compose -p "$project" ps -q &>/dev/null || docker-compose -p "$project" ps -q &>/dev/null)
        if [ -n "$running_services" ]; then
            echo "${YELLOW}⚠️  Detected running Docker Compose project: ${BOLD}$project${NORMAL}"

            if ask_yes_no "Do you want to stop ${BOLD}${project}${NORMAL}?"; then
                docker compose -p "$project" down &>/dev/null || docker-compose -p "$project" down &>/dev/null
                echo "${GREEN}✅ ${project} stopped.${NORMAL}"

                if ask_yes_no "Do you want to clean volumes and all data from ${BOLD}${project}${NORMAL}?"; then
                    docker volume rm -f lago_rsa_data lago_postgres_data lago_redis_data lago_storage_data
                    echo "${GREEN}✅ ${project} data has been cleaned up.${NORMAL}"
                fi
            else
                echo "${RED}⚠️ Please manually stop ${project} before proceeding.${NORMAL}"
                exit 1
            fi
        fi
    done
}

# Checks existing deployments
echo "${CYAN}${BOLD}🔍 Checking for existing Lago deployments...${NORMAL}"
check_and_stop_containers
echo ""

templates=(
    "Quickstart|One-line Docker run command, ideal for testing"
    "Local|Local installation of Lago, without SSL support"
    "Light|Light Lago installation, ideal for small production usage"
    "Production|Optimized Production Setup for scalability and performances"
)

# Display Templates
echo "${BOLD}📋 Available Deployments:${NORMAL}"
i=1
for template in "${templates[@]}"; do
    IFS='|' read -r key desc <<< "$template"
    echo "${YELLOW}[$i]${NORMAL} ${BOLD}${key}${NORMAL} - ${desc}"
    ((i++))
done
echo ""

while true; do
    read -p "${CYAN}👉 Enter your choice [1-$((${#templates[@]}))]: ${NORMAL}" choice </dev/tty
    if [[ "$choice" =~ ^[1-9][0-9]*$ ]] && (( choice >= 1 && choice <= ${#templates[@]} )); then
        selected="${templates[$((choice-1))]}"
        IFS='|' read -r selected_key selected_desc <<< "$selected"
        break
    else
        echo ""
        echo "${RED}⚠️  Invalid choice, please try again.${NORMAL}"
        echo ""
    fi
done

echo ""

profile="all"

# A new install has no .env and no database volume. If docker cannot list the volumes, the script
# cannot tell, so it asks before it generates encryption keys. An external database is checked later.
new_install=false
if [ ! -f "$ENV_FILE" ] && volumes=$(docker volume ls -q --filter name=lago_postgres_data 2>/dev/null) && [ -z "$volumes" ]; then
    new_install=true
fi
# The bundled database takes POSTGRES_PASSWORD only when its volume is created, also when .env exists
new_db=false
if volumes=$(docker volume ls -q --filter name=lago_postgres_data 2>/dev/null) && [ -z "$volumes" ]; then
    new_db=true
fi

# Download docker-compose file based on choice
case "$selected_key" in
    "Local")
        echo "${CYAN}${BOLD}🚀 Downloading Local deployment files...${NORMAL}"
        if curl -sf -o docker-compose.yml https://deploy.getlago.com/docker-compose.local.yml; then
            echo "${GREEN}✅ Successfully downloaded Local deployment files${NORMAL}"
        else
            echo "${RED}❌ Failed to download Local deployment files${NORMAL}"
            exit 1
        fi
        ;;
    "Light")
        echo "${CYAN}${BOLD}🚀 Downloading Light deployment files...${NORMAL}"
        # Keep an existing .env: it holds the secrets of this install
        if curl -sf -o docker-compose.yml https://deploy.getlago.com/docker-compose.light.yml &&
            { [ -f "$ENV_FILE" ] || curl -sf -o "$ENV_FILE" https://deploy.getlago.com/.env.light.example; }; then
            echo "${GREEN}✅ Successfully downloaded Light deployment files${NORMAL}"
        else
            echo "${RED}❌ Failed to download Light deployment files${NORMAL}"
            exit 1
        fi
        ;;
    "Production")
        echo "${CYAN}${BOLD}🚀 Downloading Production deployment files...${NORMAL}"
        # Keep an existing .env: it holds the secrets of this install
        if curl -sf -o docker-compose.yml https://deploy.getlago.com/docker-compose.production.yml &&
            { [ -f "$ENV_FILE" ] || curl -sf -o "$ENV_FILE" https://deploy.getlago.com/.env.production.example; }; then
            echo "${GREEN}✅ Successfully downloaded Production deployment files${NORMAL}"
        else
            echo "${RED}❌ Failed to download Production deployment files${NORMAL}"
            exit 1
        fi
        ;;
esac

echo ""

# Check if domain has A record
check_domain_dns() {
    local domain="$1"
    
    # Remove protocol if present
    domain=$(echo "$domain" | sed -E 's|^https?://||')
    
    echo "${CYAN}${BOLD}🔍 Checking DNS A record for ${domain}...${NORMAL}"
    
    if command -v dig &> /dev/null; then
        if dig +short A "$domain" | grep -q '^[0-9]'; then
            echo "${GREEN}✅ Valid A record found for ${BOLD}${domain}${NORMAL}"
            return 0
        else
            echo "${RED}❌ No valid A record found for ${BOLD}${domain}${NORMAL}"
            return 1
        fi
    elif command -v nslookup &> /dev/null; then
        if nslookup "$domain" | grep -q 'Address: [0-9]'; then
            echo "${GREEN}✅ Valid A record found for ${BOLD}${domain}${NORMAL}"
            return 0
        else
            echo "${RED}❌ No valid A record found for ${BOLD}${domain}${NORMAL}"
            return 1
        fi
    else
        echo "${YELLOW}⚠️ Cannot check domain DNS record - neither dig nor nslookup available${NORMAL}"
        return 2
    fi
}

# Check Env Vars depending on the deployment
if [[ "$selected_key" == "Light" || "$selected_key" == "Production" ]]; then
    mandatory_vars=("LAGO_DOMAIN" "LAGO_ACME_EMAIL")
    external_pg=false
    external_redis=false

    if [[ -n "$LAGO_DOMAIN" ]]; then
        check_domain_dns "$LAGO_DOMAIN"
        if [[ $? -eq 1 ]] && ! ask_yes_no "No valid DNS record found. Continue anyway?"; then
            echo "${YELLOW}⚠️ Deployment aborted.${NORMAL}"
            exit 1
        fi
    fi

    if ask_yes_no "Do you want to use an external PostgreSQL instance?"; then
        mandatory_vars+=("POSTGRES_HOST" "POSTGRES_USER" "POSTGRES_PASSWORD" "POSTGRES_PORT" "POSTGRES_DB")
        external_pg=true

        if ask_yes_no "Does your PG Database use an other schema than public?"; then
            mandatory_vars+=("POSTGRES_SCHEMA")
        fi
    fi

    if ask_yes_no "Do you want to use an external Redis instance?"; then
        mandatory_vars+=("REDIS_HOST" "REDIS_PORT")
        external_redis=true

        if ask_yes_no "Does you Redis instance need a password?"; then
            mandatory_vars+=("REDIS_PASSWORD")
        fi
    fi
    
    if $external_pg && $external_redis; then
        profile="all-no-db"
    elif $external_pg; then
        profile="all-no-pg"
    elif $external_redis; then
        profile="all-no-redis"
    fi

    echo ""

    echo "${CYAN}${BOLD}🔧 Checking mandatory environment variables...${NORMAL}"

    # Load Existing .env values
    if [ -f "$ENV_FILE" ]; then
        # shellcheck disable=SC2046
        export $(grep -v '^#' "$ENV_FILE" | xargs)
        echo "${GREEN}✅ Loaded existing .env file.${NORMAL}"
    else
        touch "$ENV_FILE"
        echo "${YELLOW}⚠️  No .env file found. Created a new one.${NORMAL}"
    fi

    for var in "${mandatory_vars[@]}"; do
        if env_var_saved "$var"; then
            echo "${GREEN}✅ $var is already set.${NORMAL}"
        else
            read -p "${YELLOW}⚠️  $var is missing. Enter value: ${NORMAL}" user_input </dev/tty
            set_env_var "$var" "$user_input"
        fi
    done

    echo "${GREEN}${BOLD}✅ .env file updated successfully.${NORMAL}"
    echo ""
fi

# Generate the secrets once. A later run keeps them: new encryption keys make the existing data
# unreadable.
if [[ "$selected_key" != "Quickstart" ]]; then
    touch "$ENV_FILE"
    chmod 600 "$ENV_FILE"
    if ! env_var_saved SECRET_KEY_BASE; then
        set_new_secret SECRET_KEY_BASE 64
        echo "${GREEN}✅ Generated SECRET_KEY_BASE.${NORMAL}"
    fi
    # No column uses the deterministic key today, so a new value makes no data unreadable
    env_var_saved LAGO_ENCRYPTION_DETERMINISTIC_KEY || set_new_secret LAGO_ENCRYPTION_DETERMINISTIC_KEY 32
    # Only a new bundled database: an existing one keeps the password it was created with
    if [ "$external_pg" != true ] && ! env_var_saved POSTGRES_PASSWORD; then
        if $new_db; then
            set_new_secret POSTGRES_PASSWORD 32
            echo "${GREEN}✅ Generated POSTGRES_PASSWORD.${NORMAL}"
        else
            echo "${YELLOW}⚠️  POSTGRES_PASSWORD is not set. The database keeps the password it was created with: \"changeme\" if you never set one.${NORMAL}"
            echo "To change it, see https://github.com/getlago/lago/blob/main/deploy/README.md#postgres-password"
        fi
    fi

    missing_keys=()
    for var in LAGO_ENCRYPTION_PRIMARY_KEY LAGO_ENCRYPTION_KEY_DERIVATION_SALT; do
        env_var_saved "$var" || missing_keys+=("$var")
    done
    if (( ${#missing_keys[@]} > 0 )); then
        if { $new_install && [ "$external_pg" != true ]; } || ask_yes_no "Generate new encryption keys? Answer no if this install already has data."; then
            for var in "${missing_keys[@]}"; do
                set_new_secret "$var" 32
            done
            echo "${GREEN}✅ Generated ${missing_keys[*]}.${NORMAL}"
        else
            echo "${RED}❌ Set ${missing_keys[*]} in ${ENV_FILE} to the values that the existing data uses.${NORMAL}"
            echo "A new install has no data: run this script again and answer y."
            echo "Until the values are set, every docker compose command of this install stops with an error."
            echo "If this install has data and you never set these values, see"
            echo "https://github.com/getlago/lago/blob/main/deploy/README.md#upgrade-an-install-that-used-the-old-defaults"
            exit 1
        fi
    fi
    echo ""
fi


# Execute selected deployment
case "$selected_key" in
    Quickstart)
        echo "${CYAN}🚧 Running quickstart Docker container...${NORMAL}"
        docker run -d --name lago-quickstart --stop-timeout 40 -v lago_quickstart_data:/data -p 3000:3000 -p 80:80 getlago/lago:latest &>/dev/null
        ;;
    Local)
        echo "${CYAN}🚧 Running Local Docker Compose deployment...${NORMAL}"
        # The template was saved as docker-compose.yml, which compose reads by default
        docker compose --profile all up -d || docker-compose --profile all up -d &>/dev/null
        ;;
    Light)
        echo "${CYAN}🚧 Running Light Docker Compose deployment...${NORMAL}"
        
        docker compose --profile "$profile" up -d &>/dev/null || \
        docker-compose --profile "$profile" up -d &>/dev/null
        ;;
    Production)
        echo "${CYAN}🚧 Running Production Docker Compose deployment...${NORMAL}"

        # --remove-orphans stops the Portainer container of an older install: it was public with docker.sock
        docker compose --profile "$profile" up -d --remove-orphans &>/dev/null || \
        docker-compose --profile "$profile" up -d --remove-orphans &>/dev/null
        ;;
esac

echo ""
echo "${GREEN}${BOLD}🎉 Lago deployment started successfully!${NORMAL}"
