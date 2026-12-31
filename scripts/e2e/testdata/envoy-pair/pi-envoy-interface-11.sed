s/ENVOY_PLUGIN_INTERFACE_VERSION=12;/ENVOY_PLUGIN_INTERFACE_VERSION=11;/
s/regained:undefined,controllerProcess:false}/regained:undefined,slackRoleOwned:false,controllerProcess:false}/
s/var controllerSlackMention=(topic)=>{const segments=topic\.split("\.");return segments\.length===5&&segments\[4\]==="mention"&&slackTopicChannel(topic)!==undefined};//
s/const controllerRetires=publishedInterface?\.roleClaim\.controllerProcess===true;/const slackRetired=publishedInterface?.roleClaim.slackRoleOwned===true;const githubRetired=publishedInterface?.roleClaim.controllerProcess===true;/
s/controllerRetires&&(topic\.startsWith(GITHUB_TOPIC_PREFIX)||controllerSlackMention(topic))?"retired"/slackRetired\&\&slackTopicChannel(topic)!==undefined||githubRetired\&\&topic.startsWith(GITHUB_TOPIC_PREFIX)?"retired"/
