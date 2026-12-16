# Generic runner for the caas image-builder CronJob: ansible + ssh, nothing site-specific.
# The playbook, inventory and watch.py come from a ConfigMap (see kustomization.yaml).
FROM python:3.12-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends openssh-client \
 && rm -rf /var/lib/apt/lists/*

# community.general provides the `make` module the playbook uses.
RUN pip install --no-cache-dir "ansible-core>=2.18,<2.19" \
 && ansible-galaxy collection install "community.general:>=10,<11" -p /usr/share/ansible/collections

# ssh refuses to run for a uid without a passwd entry.
RUN useradd --uid 1000 --user-group --create-home --home-dir /home/builder builder
ENV HOME=/home/builder
USER 1000:1000
ENTRYPOINT ["python3", "/playbook/watch.py"]
