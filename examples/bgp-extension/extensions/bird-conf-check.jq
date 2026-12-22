# Writes the config that bird-conf's check parses. It defines a constant for each password in
# bird.conf, as the node does from its credentials, and then includes bird.conf, whose path is
# $conf.
([scan("'secret_[^']*'")] | unique[] | "define \(.) = \"checked\";"),
"include \"\($conf)\";"
